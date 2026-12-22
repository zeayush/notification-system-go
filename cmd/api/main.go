// Command api serves the HTTP API. It is wiring only (PLAN §24.1): read config,
// construct the concrete types, run. It grows each day as services are added.
//
//	api              serve
//	api healthcheck  GET /healthz on the local port; exit 0 or 1 (for the
//	                 distroless image, which has no shell or curl)
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // timezone validation must not depend on the image's zoneinfo

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/zeayush/notification-system-go/internal/config"
	"github.com/zeayush/notification-system-go/internal/dispatch"
	"github.com/zeayush/notification-system-go/internal/httpapi"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/platform/pg"
	"github.com/zeayush/notification-system-go/internal/platform/redisx"
	"github.com/zeayush/notification-system-go/internal/queue"
	"github.com/zeayush/notification-system-go/internal/store/postgres"
	"github.com/zeayush/notification-system-go/internal/template"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck(os.Getenv("HTTP_ADDR")))
	}
	os.Exit(run())
}

// run returns the exit code instead of calling os.Exit or log.Fatal, so the
// deferred cleanups (pool.Close, stop) actually run.
func run() int {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	log := logging.New(os.Stdout, cfg.LogFormat, cfg.LogLevel).With("service", "api", "version", version)
	slog.SetDefault(log) // for third-party libraries only; our code gets log injected

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	pool, err := pg.Open(ctx, cfg.PG.Pool("notify-api"))
	if err != nil {
		log.Error("open postgres", logging.Err(err))
		return 1
	}
	defer pool.Close()

	// Redis down at start is not fatal: the API accepts sends without it and the
	// sweeper enqueues them later (PLAN §8 step 7). A malformed URL is fatal.
	rdb, err := redisx.Open(ctx, cfg.Redis.Options())
	if rdb == nil {
		log.Error("open redis", logging.Err(err))
		return 1
	}
	defer rdb.Close()
	if err != nil {
		log.Warn("redis unavailable at start; running degraded", logging.Err(err))
	}

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	st := postgres.New(pool, ids.V7{})
	renderer := template.NewRenderer(st)

	// *postgres.Store.WithTx takes func(*postgres.Tx) error; dispatch wants
	// func(dispatch.Tx) error. Go has no variance, so bridge it here and keep
	// dispatch free of any store import.
	runTx := dispatch.TxRunner(func(ctx context.Context, fn func(dispatch.Tx) error) error {
		return st.WithTx(ctx, func(tx *postgres.Tx) error { return fn(tx) })
	})
	// The API only writes to streams (XADD creates them); the workers create
	// the consumer groups.
	sender := dispatch.New(runTx, st, queue.New(rdb, log), template.NewCatalog(st, clock.Real{}),
		clock.Real{}, ids.V7{}, log, dispatch.NewMetrics(reg), dispatch.Config{
			Horizon:     cfg.Sweep.Horizon,
			MaxAttempts: cfg.Retry.MaxAttempts,
			MaxSendAt:   dispatch.DefaultMaxSendAt,
			PhoneRegion: cfg.PhoneDefaultRegion,
			Encode:      httpapi.EncodeAccepted,
		})

	srv := httpapi.New(cfg.HTTPAddr, httpapi.Deps{
		Log:            log,
		Registry:       reg,
		Auth:           st,
		Users:          st,
		Templates:      template.NewAdmin(st, renderer),
		Dispatch:       sender,
		Notifications:  st,
		PingPostgres:   st.Ping,
		PingRedis:      func(ctx context.Context) error { return rdb.Ping(ctx).Err() },
		RequestTimeout: cfg.RequestTimeout,
		PhoneRegion:    cfg.PhoneDefaultRegion,
		Clock:          clock.Real{},
		IDs:            ids.V7{},
	})

	log.Info("listening", slog.String("addr", cfg.HTTPAddr))
	if err := srv.Run(ctx, cfg.ShutdownDrain); err != nil {
		log.Error("server stopped", logging.Err(err))
		return 1
	}
	return 0
}

// healthcheck probes the local /healthz. addr is HTTP_ADDR (":8080" by default).
func healthcheck(addr string) int {
	if addr == "" {
		addr = ":8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/healthz", nil)
	if err != nil {
		return 1
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
