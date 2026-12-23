package httpapi

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// The route label must be the mux pattern, captured through routeInfo; an
// empty label means a middleware handed the mux a request copy and the
// pattern was lost.
func TestMetrics_RouteLabelIsThePattern(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.users.users["u1"] = domain.User{ID: "u1"}
	h.do(t, http.MethodGet, "/v1/users/u1", h.sendKey, "")
	h.do(t, http.MethodGet, "/nowhere", "", "")

	got, err := testutil.GatherAndCount(h.reg, "notif_api_requests_total")
	if err != nil || got != 2 {
		t.Fatalf("series = %d (%v); want 2", got, err)
	}
	mfs, err := h.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]bool{}
	for _, mf := range mfs {
		if mf.GetName() != "notif_api_requests_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "route" {
					routes[l.GetValue()] = true
				}
			}
		}
	}
	if !routes["GET /v1/users/{id}"] || !routes["unmatched"] {
		t.Fatalf("route labels = %v", routes)
	}
}

func TestRequestID_ReusedWhenSafeGeneratedOtherwise(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	req := newReq(t, http.MethodGet, "/healthz")
	req.Header.Set("X-Request-ID", "abc-123")
	if got := serve(h, req).Header().Get("X-Request-ID"); got != "abc-123" {
		t.Fatalf("X-Request-ID = %q; want the caller's", got)
	}

	req = newReq(t, http.MethodGet, "/healthz")
	req.Header.Set("X-Request-ID", "<script>")
	if got := serve(h, req).Header().Get("X-Request-ID"); got == "<script>" || got == "" {
		t.Fatalf("X-Request-ID = %q; want a generated one", got)
	}
}

func TestRecover_PanicBecomes500AndIsCounted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.users.users["boom"] = domain.User{ID: "boom"}
	reg := prometheus.NewRegistry()
	d := h.deps()
	d.Registry, d.Users = reg, &panicUsers{fakeUsers: h.users}
	h.handler = New("127.0.0.1:0", d).Handler()

	rec := h.do(t, http.MethodGet, "/v1/users/boom", h.sendKey, "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d; want 500", rec.Code)
	}
	if got := counterValue(t, reg, "notif_api_panics_total"); got != 1 {
		t.Fatalf("panics = %v; want 1", got)
	}
	// The process survives: the next request is served normally.
	if rec := h.do(t, http.MethodGet, "/healthz", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("healthz after panic: %d", rec.Code)
	}
}

// panicUsers panics in GetUser and delegates everything else.
type panicUsers struct{ *fakeUsers }

func (panicUsers) GetUser(context.Context, string) (domain.User, error) { panic("boom") }

func counterValue(t *testing.T, reg *prometheus.Registry, name string) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var sum float64
	for _, mf := range mfs {
		if mf.GetName() == name {
			for _, m := range mf.GetMetric() {
				sum += m.GetCounter().GetValue()
			}
		}
	}
	return sum
}

func TestReadyz(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := h.do(t, http.MethodGet, "/readyz", "", "")
	var body readyBody
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusOK || body.Status != "ready" || body.Postgres != "ok" {
		t.Fatalf("readyz = %d %+v", rec.Code, body)
	}
	h.srv.ready.Store(false)
	if rec := h.do(t, http.MethodGet, "/readyz", "", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("draining readyz = %d; want 503", rec.Code)
	}
}

func TestReadyz_RedisDownIsDegradedButReady(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	d := h.deps()
	d.Registry = nil // the harness's registry already holds this package's metrics
	d.PingRedis = func(context.Context) error { return domain.ErrUnavailable }
	srv := New("127.0.0.1:0", d)
	srv.ready.Store(true)
	h.handler = srv.Handler()
	rec := h.do(t, http.MethodGet, "/readyz", "", "")
	var body readyBody
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusOK || body.Status != "degraded" || body.Redis != "down" {
		t.Fatalf("readyz = %d %+v; want 200 degraded", rec.Code, body)
	}
}

// Pings are cached for healthTTL, and a hung-up client doesn't poison the
// cache.
func TestReadyz_PingsAreCached(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var pings atomic.Int32
	d := h.deps()
	d.Registry = nil
	d.PingPostgres = func(ctx context.Context) error { pings.Add(1); return ctx.Err() }
	srv := New("127.0.0.1:0", d)
	srv.ready.Store(true)
	h.handler = srv.Handler()

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	req := newReq(t, http.MethodGet, "/readyz").WithContext(cancelled)
	if rec := serve(h, req); rec.Code != http.StatusOK {
		t.Fatalf("readyz with a cancelled request = %d; want 200 (the ping is detached)", rec.Code)
	}
	for range 5 {
		h.do(t, http.MethodGet, "/readyz", "", "")
	}
	if n := pings.Load(); n != 1 {
		t.Fatalf("pings = %d within the TTL; want 1", n)
	}
	h.clock.Advance(healthTTL)
	h.do(t, http.MethodGet, "/readyz", "", "")
	if n := pings.Load(); n != 2 {
		t.Fatalf("pings = %d after the TTL; want 2", n)
	}
}

func TestReadyz_PostgresDownIsUnavailable(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	d := h.deps()
	d.Registry = nil
	d.PingPostgres = func(context.Context) error { return domain.ErrUnavailable }
	srv := New("127.0.0.1:0", d)
	srv.ready.Store(true)
	h.handler = srv.Handler()
	rec := h.do(t, http.MethodGet, "/readyz", "", "")
	var body readyBody
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusServiceUnavailable || body.Status != "unavailable" || body.Postgres != "down" {
		t.Fatalf("readyz = %d %+v; want 503 unavailable", rec.Code, body)
	}
}

// Shutdown: /readyz turns 503 while the listener still accepts, and an
// in-flight request completes before Serve returns.
func TestServe_DrainsThenWaitsForInFlightRequests(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.users.users["u1"] = domain.User{ID: "u1"}
	h.users.block = make(chan struct{})

	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- h.srv.Serve(ctx, ln, 300*time.Millisecond) }()

	inflight := make(chan int, 1)
	go func() {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/v1/users/u1", nil)
		req.Header.Set("Authorization", "Bearer "+h.sendKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			inflight <- 0
			return
		}
		resp.Body.Close()
		inflight <- resp.StatusCode
	}()
	waitFor(t, func() bool { return h.auth.lookups.Load() == 1 }) // the request is in the handler

	cancel()
	waitFor(t, func() bool {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/readyz", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusServiceUnavailable
	})

	close(h.users.block)
	if code := <-inflight; code != http.StatusOK {
		t.Fatalf("in-flight request got %d; want 200", code)
	}
	if err := <-served; err != nil {
		t.Fatalf("Serve = %v", err)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met within 5s")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
