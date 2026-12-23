package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/tracking"
)

// Server timeouts (A17). Without ReadHeaderTimeout a client that sends headers
// byte by byte holds a connection for ever (Slowloris).
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	writeTimeout      = 15 * time.Second
	idleTimeout       = 60 * time.Second
	maxHeaderBytes    = 16 << 10
	shutdownTimeout   = 20 * time.Second
)

// Deps are the server's collaborators. Log, Auth, Users, Templates, Dispatch,
// Notifications and PingPostgres are required; New panics without them (a
// wiring bug).
type Deps struct {
	Log           *slog.Logger
	Registry      *prometheus.Registry // metrics are registered here and served on /metrics
	Auth          AuthStore
	Users         UserStore
	Templates     TemplateAdmin
	Dispatch      Dispatcher
	Notifications NotificationStore

	PingPostgres PingFunc // required for /readyz
	PingRedis    PingFunc // optional: Redis down means degraded, not unready

	// Receipts enables the tracking routes (/t/o, /t/c, /u,
	// /v1/receipts/push); Signer is then required to verify their tokens.
	Receipts Receipts
	Signer   *tracking.Signer

	// Demo, if set, serves the web push demo page (/demo); see demo.go.
	Demo *Demo

	// Webhooks, if its Receipts is set, serves the SMS delivery-report
	// webhooks (/webhooks/...); see receipts.go.
	Webhooks Webhooks

	// Chaos, if set, serves /admin/chaos for ChaosProviders.
	Chaos          ChaosAdmin
	ChaosProviders []string

	// DeadLetters and Redrive, if both set, serve /admin/deliveries.
	DeadLetters DeadLetters
	Redrive     Redriver

	// Broadcasts, if set, serves /v1/broadcasts.
	Broadcasts Broadcaster

	// RequestTimeout is the per-request context deadline (default 5s).
	RequestTimeout time.Duration
	// PhoneRegion parses numbers without a country code (default "IN").
	PhoneRegion string

	Clock clock.Clock // default clock.Real
	IDs   ids.Gen     // request IDs; default ids.V7
}

// Server is the API's HTTP server and its lifecycle.
type Server struct {
	srv   *http.Server
	log   *slog.Logger
	ready atomic.Bool // false while draining
}

// New builds the server and its routes.
func New(addr string, d Deps) *Server {
	if d.Log == nil || d.Auth == nil || d.Users == nil || d.Templates == nil || d.Dispatch == nil ||
		d.Notifications == nil || d.PingPostgres == nil {
		panic("httpapi.New: missing required dependency")
	}
	if d.Receipts != nil && d.Signer == nil {
		panic("httpapi.New: Receipts without a Signer")
	}
	if d.Registry == nil {
		d.Registry = prometheus.NewRegistry()
	}
	if d.RequestTimeout <= 0 {
		d.RequestTimeout = 5 * time.Second
	}
	if d.PhoneRegion == "" {
		d.PhoneRegion = "IN"
	}
	if d.Clock == nil {
		d.Clock = clock.Real{}
	}
	if d.IDs == nil {
		d.IDs = ids.V7{}
	}

	s := &Server{log: d.Log}
	s.srv = &http.Server{
		Addr:              addr,
		Handler:           s.routes(d),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(d.Log.Handler(), slog.LevelWarn),
	}
	return s
}

// routes registers every route in one place, so the whole API surface reads
// top to bottom here.
func (s *Server) routes(d Deps) http.Handler {
	m := newMetrics(d.Registry)
	e := &errorWriter{log: d.Log}
	auth := newAuthenticator(d.Auth, d.Clock, e)
	h := &handlers{
		users:         d.Users,
		templates:     d.Templates,
		dispatch:      d.Dispatch,
		notifications: d.Notifications,
		errs:          e,
		phoneRegion:   d.PhoneRegion,
		ready:         s.ready.Load,
		health:        newHealth(d.PingPostgres, d.PingRedis, d.Clock),
	}

	// Each group wrapper records the matched pattern for logs and metrics
	// (see route in middleware.go) before any per-group middleware runs, and
	// sets the group's body limit, so the limit is visible here with the routes.
	public := func(fn http.HandlerFunc) http.Handler {
		return route(bodyLimit(maxBodyBytes)(fn))
	}
	send := func(fn http.HandlerFunc) http.Handler {
		return route(bodyLimit(maxBodyBytes)(auth.require(domain.ScopeSend)(fn)))
	}
	// sendOrDemo admits the demo page's public key too; the handler limits
	// what it may do (registerDevice: demo_ users only).
	sendOrDemo := func(fn http.HandlerFunc) http.Handler {
		return route(bodyLimit(maxBodyBytes)(auth.require(domain.ScopeSend, domain.ScopeDemo)(fn)))
	}
	admin := func(fn http.HandlerFunc) http.Handler {
		return route(bodyLimit(maxTemplateBodyBytes)(auth.require(domain.ScopeAdmin)(fn)))
	}

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", public(h.healthz))
	mux.Handle("GET /readyz", public(h.readyz))
	mux.Handle("GET /metrics", route(promhttp.HandlerFor(d.Registry, promhttp.HandlerOpts{})))

	mux.Handle("PUT /v1/users/{id}", send(h.putUser))
	mux.Handle("GET /v1/users/{id}", send(h.getUser))
	mux.Handle("DELETE /v1/users/{id}", send(h.deleteUser))
	mux.Handle("POST /v1/users/{id}/devices", sendOrDemo(h.registerDevice))
	mux.Handle("DELETE /v1/users/{id}/devices/{token}", send(h.removeDevice))
	mux.Handle("GET /v1/users/{id}/preferences", send(h.getPreferences))
	mux.Handle("PUT /v1/users/{id}/preferences", send(h.putPreferences))
	mux.Handle("GET /v1/users/{id}/deliveries", send(h.userDeliveries))

	mux.Handle("POST /v1/notifications", send(h.sendNotification))
	mux.Handle("GET /v1/notifications/{id}", send(h.getNotification))

	mux.Handle("POST /v1/templates", admin(h.createTemplate))
	mux.Handle("GET /v1/templates/{key}", admin(h.getTemplate))
	mux.Handle("POST /v1/templates/{key}/versions", admin(h.createVersion))
	mux.Handle("POST /v1/templates/{key}/publish", admin(h.publishTemplate))
	mux.Handle("POST /v1/templates/{key}/preview", admin(h.previewTemplate))

	// Broadcasts (PLAN §9): creating and cancelling one is an operator's act;
	// progress is readable with a send key, scoped to its own client (A13).
	if d.Broadcasts != nil {
		b := &broadcasts{svc: d.Broadcasts, errs: e}
		mux.Handle("POST /v1/broadcasts", admin(b.create))
		mux.Handle("GET /v1/broadcasts/{id}", send(b.progress))
		mux.Handle("POST /v1/broadcasts/{id}/cancel", admin(b.cancel))
	}

	// Tracking (PLAN §14): unauthenticated, the signed token is the credential.
	if d.Receipts != nil {
		t := &tracker{signer: d.Signer, receipts: d.Receipts, log: d.Log, m: m, errs: e}
		tracked := func(fn http.HandlerFunc) http.Handler {
			return route(bodyLimit(maxTrackingBodyBytes)(fn))
		}
		mux.Handle("GET /t/o/{file}", tracked(t.openPixel))
		mux.Handle("GET /t/c/{token}", tracked(t.click))
		mux.Handle("GET /u/{token}", tracked(t.unsubscribePage))
		mux.Handle("POST /u/{token}", tracked(t.unsubscribe))
		mux.Handle("POST /v1/receipts/push", tracked(t.pushReceipt))
	}

	if d.Demo != nil {
		d.Demo.register(mux, public)
	}

	// SMS delivery reports (PLAN §14): authenticated by a path secret
	// (MSG91) or a request signature (Twilio), not an API key.
	if wh := d.Webhooks; wh.Receipts != nil {
		w := &webhooks{cfg: wh, errs: e, log: d.Log}
		if wh.MSG91Secret != "" {
			mux.Handle("POST /webhooks/msg91/{secret}", public(w.msg91))
		}
		if wh.TwilioAuthToken != "" {
			mux.Handle("POST /webhooks/twilio/status", public(w.twilio))
		}
	}

	if d.Chaos != nil {
		c := &chaosAdmin{chaos: d.Chaos, providers: d.ChaosProviders, errs: e}
		mux.Handle("GET /admin/chaos", admin(c.list))
		mux.Handle("POST /admin/chaos/{provider}", admin(c.set))
	}

	if d.DeadLetters != nil && d.Redrive != nil {
		dl := &deadLetterAdmin{list: d.DeadLetters, redrive: d.Redrive, errs: e}
		mux.Handle("GET /admin/deliveries", admin(dl.deadLetters))
		mux.Handle("POST /admin/deliveries/{id}/retry", admin(dl.retry))
	}

	// Outermost first: observe → recover → timeout → mux. Body limits are per
	// route group (above); a request no route matches never has its body read.
	return chain(mux,
		observe(d.Log, m, d.IDs),
		recoverPanics(d.Log, m, e),
		timeout(d.RequestTimeout),
	)
}

// Handler returns the root handler, for tests.
func (s *Server) Handler() http.Handler { return s.srv.Handler }

// Run listens on the configured address and serves until ctx is done, then
// drains and shuts down (see Serve).
func (s *Server) Run(ctx context.Context, drain time.Duration) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.srv.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.srv.Addr, err)
	}
	return s.Serve(ctx, ln, drain)
}

// Serve serves on ln until ctx is done. Then it reports not-ready on /readyz for
// drain, so the load balancer stops routing here while the listener still
// accepts, and finally shuts down, waiting up to 20 s for in-flight requests (A17).
func (s *Server) Serve(ctx context.Context, ln net.Listener, drain time.Duration) error {
	s.ready.Store(true)
	errc := make(chan error, 1)
	go func() { errc <- s.srv.Serve(ln) }() // owned: every return path below receives from errc

	select {
	case err := <-errc:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	s.ready.Store(false)
	s.log.Info("draining", slog.Duration("for", drain))
	time.Sleep(drain)

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	shutdownErr := s.srv.Shutdown(shutdownCtx)
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	if shutdownErr != nil {
		return fmt.Errorf("shutdown: %w", shutdownErr)
	}
	s.log.Info("stopped")
	return nil
}
