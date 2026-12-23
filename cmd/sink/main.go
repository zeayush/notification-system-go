// Command sink is a fake provider for local runs, tests and benchmarks
// (PLAN §3): it accepts messages, records them in a ledger, and fails on
// demand through knobs.
//
// It serves the generic endpoint of the sink sender, an SMTP server for the
// email channel (smtp.go), FCM's send endpoint for push (fcm.go), and MSG91's
// and Twilio's for SMS (sms.go), which report delivery back to the API.
//
//	SMTP on -smtp-addr          ledger by Message-ID; "bounce*" recipients → 550
//	POST /generic/{channel}     a provider.Message as JSON → {"id": "sink-…"}
//	POST /v1/projects/{p}/messages:send
//	                            FCM v1; ledger by delivery_id:token; "dead*" → UNREGISTERED
//	POST /api/v5/flow           MSG91; ledger by the "ref" variable; DLR to -msg91-dlr-url
//	POST /2010-04-01/Accounts/{sid}/Messages.json
//	                            Twilio; ledger by StatusCallback's d; signed callback
//	GET  /smtp/messages/{id}    the decoded email for a delivery ID
//	GET  /fcm/messages/{id}     the FCM messages for a delivery ID
//	GET  /ledger/summary        {received, unique, duplicates}
//	GET  /ledger/export         CSV delivery_id,count
//	GET  /ledger/{id}           {delivery_id, count, first_received_at}
//	POST /ledger/reset
//	GET  /knobs                 every knob
//	POST /knobs/{provider}      {latency_ms, error_rate, error_status, dlr_delay_ms}
//	GET  /healthz
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/emersion/go-smtp"
)

func main() {
	addr := flag.String("addr", ":8090", "HTTP listen address")
	smtpAddr := flag.String("smtp-addr", ":2525", `SMTP listen address ("" disables it)`)
	msg91DLR := flag.String("msg91-dlr-url", "", `where MSG91 delivery reports go: the API's /webhooks/msg91/{secret} ("" sends none)`)
	twilioToken := flag.String("twilio-token", "sink", "Twilio auth token that signs status callbacks (TWILIO_AUTH_TOKEN)")
	callbackBase := flag.String("callback-base", "", `scheme and host to call Twilio's StatusCallback on, e.g. http://lb:8080 ("" calls it as given)`)
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stdout, nil)).With("service", "sink")

	mux := http.NewServeMux()
	l, k, mb := newLedger(), newKnobs(), newMailbox()
	l.routes(mux)
	k.routes(mux)
	mb.routes(mux)
	genericRoutes(mux, l, k)
	fcmRoutes(mux, l, k, newFCMBox())
	(&smsFakes{
		l: l, k: k, log: log, hc: &http.Client{Timeout: dlrTimeout},
		msg91DLRURL: *msg91DLR, twilioToken: *twilioToken, callbackBase: *callbackBase,
	}).routes(mux)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	srv := &http.Server{
		Addr:              *addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		// Long enough for a 60s latency knob.
		WriteTimeout: 90 * time.Second,
		IdleTimeout:  2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	if *smtpAddr != "" {
		smtpSrv := newSMTPServer(*smtpAddr, l, k, mb)
		go func() { // owned: ends when smtpSrv is closed below, or on a listen error
			log.Info("smtp listening", slog.String("addr", *smtpAddr))
			if err := smtpSrv.ListenAndServe(); err != nil && !errors.Is(err, smtp.ErrServerClosed) {
				log.Error("smtp server failed", slog.String("err", err.Error()))
				stop()
			}
		}()
		defer func() { _ = smtpSrv.Close() }()
	}

	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()

	log.Info("listening", slog.String("addr", *addr))
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("server failed", slog.String("err", err.Error()))
		os.Exit(1) //nolint:gocritic // exitAfterDefer: nothing deferred needs to run on this path
	}
	s := l.summary()
	log.Info("stopped", slog.Int("received", s.Received), slog.Int("unique", s.Unique), slog.Int("duplicates", s.Duplicates))
}
