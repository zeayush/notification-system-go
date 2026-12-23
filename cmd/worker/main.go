// Command worker runs the delivery pools, the delayed-queue mover, the repair
// sweeper (with the daily retention job), the receipt reconciler and the
// broadcast fan-out; WORKER_ROLES chooses which (PLAN §24.13). It is wiring
// only.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
	_ "time/tzdata" // templates format times in the user's timezone

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/sync/errgroup"

	"github.com/zeayush/notification-system-go/internal/config"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/platform/pg"
	"github.com/zeayush/notification-system-go/internal/platform/redisx"
	"github.com/zeayush/notification-system-go/internal/platform/run"
	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/queue"
	"github.com/zeayush/notification-system-go/internal/receipts"
	"github.com/zeayush/notification-system-go/internal/store/postgres"
	"github.com/zeayush/notification-system-go/internal/template"
	"github.com/zeayush/notification-system-go/internal/tracking"
	"github.com/zeayush/notification-system-go/internal/worker"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

// shutdownCeiling bounds the drain after SIGTERM (PLAN §24.6 step 7). It
// must stay under the orchestrator's kill grace period (30s by default).
const shutdownCeiling = 25 * time.Second

func main() { os.Exit(runWorker()) }

func runWorker() int {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	// Emails and pushes carry signed tracking links; without keys they
	// can't be built.
	if err := cfg.Tracking.Require(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	signer, err := tracking.NewSigner(cfg.Tracking.KeyBytes(), cfg.Tracking.ActiveKID)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	log := logging.New(os.Stdout, cfg.LogFormat, cfg.LogLevel).With("service", "worker", "version", version)
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	pool, err := pg.Open(ctx, cfg.PG.Pool("notify-worker"))
	if err != nil {
		log.Error("open postgres", logging.Err(err))
		return 1
	}
	defer pool.Close()
	rdb, err := redisx.Open(ctx, cfg.Redis.Options())
	if rdb == nil {
		log.Error("open redis", logging.Err(err))
		return 1
	}
	defer rdb.Close()
	if err != nil {
		// Not fatal: every loop retries, and the sweeper rebuilds whatever a
		// Redis that comes back empty has lost.
		log.Warn("redis unavailable at start; loops will retry", logging.Err(err))
	}

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	metrics, loops := worker.NewMetrics(reg), run.NewMetrics(reg)

	clk := clock.Real{}
	st := postgres.New(pool, ids.V7{})
	queue.SetPriorityIsolation(cfg.PriorityIsolation)
	q := queue.New(rdb, log)
	// The reader recreates a missing group by itself (A5); this only saves the
	// first read the round trip.
	if err := q.EnsureGroups(ctx); err != nil {
		log.Warn("create consumer groups", logging.Err(err))
	}

	channels, closeSenders, err := buildChannels(ctx, senderDeps{
		cfg: cfg, hc: providerHTTPClient(), clock: clk, signer: signer,
		chaos: q, log: log, m: provider.NewMetrics(reg), reg: reg,
	})
	if err != nil {
		log.Error("build senders", logging.Err(err))
		return 1
	}
	// Deferred, so it runs after g.Wait below: no send is in flight by then.
	defer closeSenders()
	renderer := template.NewRenderer(st)
	policy := worker.Policy{Base: cfg.Retry.Base, Cap: cfg.Retry.Cap, Rand: rand.Float64}

	g, gctx := errgroup.WithContext(ctx)
	host, _ := os.Hostname()
	consumer := host + "-" + strconv.Itoa(os.Getpid())
	started := 0
	for _, ch := range domain.DeliverableChannels() {
		if !cfg.Worker.Has(string(ch)) {
			continue
		}
		cd := channels[ch]
		proc := worker.NewProcessor(worker.ProcessorDeps{
			Clock: clk, Renderer: renderer, Builder: cd.builder, Sender: cd.sender, Policy: policy,
			Meta: cd.meta, SendTimeout: cfg.Worker.SendTimeout, Log: log, Metrics: metrics,
		})
		for _, prio := range []domain.Priority{domain.PriorityHigh, domain.PriorityBulk} {
			size := cfg.Worker.Pools[config.PoolKey{Channel: ch, Priority: prio}]
			if size == 0 {
				continue // configured off for this process
			}
			p := worker.NewPool(worker.PoolConfig{
				Channel: ch, Priority: prio, Size: size, Batch: cfg.Worker.ClaimBatch, Block: redisx.XReadBlock,
				Lease: cfg.Worker.Lease, Skew: cfg.Worker.ClaimSkew,
				ReclaimEvery: cfg.Worker.ReclaimEvery, ReclaimIdle: cfg.Worker.ReclaimIdle,
				FlushEvery: cfg.Worker.ResultFlush[prio],
			}, consumer, st, q, proc, log, metrics)
			g.Go(func() error { return p.Run(gctx) })
			started++
		}
	}
	if cfg.Worker.Has(config.RoleMover) {
		// Queue depth comes from the mover's process only: one replica's view,
		// so summing across replicas doesn't double the backlog.
		reg.MustRegister(queue.NewCollector(q))
		g.Go(func() error {
			return run.Every(gctx, "mover", cfg.Worker.MoverInterval, log, loops, func(ctx context.Context) error {
				return q.MoveAllDue(ctx, clk.Now, cfg.Worker.MoverBatch)
			})
		})
		started++
	}
	if cfg.Worker.Has(config.RoleSweeper) {
		sw := worker.NewSweeper(st, q, worker.SweepConfig{
			LockKey:      postgres.LockSweeper,
			Interval:     cfg.Sweep.Interval,
			EnqueueGrace: cfg.Sweep.EnqueueGrace,
			Horizon:      cfg.Sweep.Horizon,
			StaleAfter:   cfg.Sweep.StaleAfter,
			Batch:        cfg.Sweep.Batch,
			PassBudget:   cfg.Sweep.PassBudget,
			ChunkGrace:   cfg.Fanout.ChunkGrace,
			ChunkRequeue: cfg.Fanout.ChunkRequeue,
		}, log, metrics, loops)
		g.Go(func() error { return sw.Run(gctx) })
		// Retention is maintenance too: daily, lock-guarded, one replica.
		rt := worker.NewRetention(st, worker.RetentionConfig{
			LockKey: postgres.LockRetention, Job: postgres.JobRetention,
			Check: time.Hour, Every: 24 * time.Hour,
			Events: cfg.Retention.Events, Receipts: cfg.Retention.Receipts, Responses: cfg.Retention.Responses,
			Batch: cfg.Retention.Batch, Pause: 100 * time.Millisecond,
		}, log, loops, reg)
		g.Go(func() error { return rt.Run(gctx) })
		started++
	}
	if cfg.Worker.Has(config.RoleReconciler) {
		rc := receipts.NewReconciler(st, receipts.ReconcilerConfig{
			Every: cfg.Receipts.ReconcileEvery, Batch: cfg.Receipts.ReconcileBatch, MaxAge: cfg.Receipts.MaxAge,
		}, log, loops, reg)
		g.Go(func() error { return rc.Run(gctx) })
		started++
	}
	if cfg.Worker.Has(config.RoleFanout) {
		for _, loop := range fanoutLoops(cfg, st, q, clk, consumer, log, loops, reg) {
			g.Go(func() error { return loop(gctx) })
			started++
		}
	}
	if started == 0 {
		log.Error("nothing to run: every role is off or every pool is sized 0")
		return 2
	}

	ops := opsServer(cfg.MetricsAddr, reg, st.Ping, cfg.PprofEnabled, log)
	log.Info("worker started", slog.Any("roles", cfg.Worker.Roles), slog.Int("loops", started))

	<-ctx.Done()
	log.Info("shutting down; draining in-flight sends")
	// If the drain hangs, exit anyway: anything still SENDING is recovered by
	// lease expiry and the sweeper (R2).
	ceiling := time.AfterFunc(shutdownCeiling, func() {
		log.Error("shutdown ceiling exceeded; exiting without a full drain", slog.Duration("ceiling", shutdownCeiling))
		os.Exit(1)
	})
	defer ceiling.Stop()

	code := 0
	if err := g.Wait(); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("worker stopped with an error", logging.Err(err))
		code = 1
	}
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = ops.Shutdown(shutdown)
	log.Info("worker stopped")
	return code
}

// opsServer serves /metrics, /healthz and /readyz (and /debug/pprof/ when
// pprofOn) on addr until shut down.
// A worker without Postgres can't claim or record anything, so /readyz is
// 503 then; without Redis it still repairs and reconciles, so that's 200.
func opsServer(addr string, reg *prometheus.Registry, pingPG func(context.Context) error, pprofOn bool,
	log *slog.Logger,
) *http.Server {
	mux := http.NewServeMux()
	if pprofOn { // PPROF_ENABLED: the runbook's tuning runs only
		mux.HandleFunc("GET /debug/pprof/", pprof.Index)
		mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	}
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{Registry: reg}))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 500*time.Millisecond)
		defer cancel()
		if err := pingPG(ctx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics server failed", logging.Err(err))
		}
	}()
	return srv
}
