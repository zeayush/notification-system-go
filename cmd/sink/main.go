// Command sink is a fake provider for local runs, tests and benchmarks
// (PLAN §3): it accepts messages, records them in a ledger, and fails on
// demand through knobs.
//
// Day 4 serves the generic endpoint of the sink sender; the FCM, MSG91,
// Twilio and SMTP fakes arrive with their channels (Days 5–7).
//
//	POST /generic/{channel}     a provider.Message as JSON → {"id": "sink-…"}
//	GET  /ledger/summary        {received, unique, duplicates}
//	GET  /ledger/export         CSV delivery_id,count
//	POST /ledger/reset
//	GET  /knobs                 every knob
//	POST /knobs/{provider}      {latency_ms, error_rate, error_status}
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
)

func main() {
	addr := flag.String("addr", ":8090", "HTTP listen address")
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stdout, nil)).With("service", "sink")

	mux := http.NewServeMux()
	l, k := newLedger(), newKnobs()
	l.routes(mux)
	k.routes(mux)
	genericRoutes(mux, l, k)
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
