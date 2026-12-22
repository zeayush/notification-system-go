package receipts

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/zeayush/notification-system-go/internal/platform/run"
)

// ReconcilerConfig paces the reconciler.
type ReconcilerConfig struct {
	Every  time.Duration
	Batch  int
	MaxAge time.Duration // an unmatched receipt older than this is dropped
	// MaxBatches bounds one pass, so a backlog is worked off over several
	// ticks instead of one unbounded transaction loop. Default 10.
	MaxBatches int
}

// Reconciler applies receipts parked before their delivery caught up (A22):
// opens and clicks on a row a worker still owned, and SMS delivery reports
// that beat the provider message ID (PLAN §24.8 E).
type Reconciler struct {
	st      ReconcileStore
	cfg     ReconcilerConfig
	log     *slog.Logger
	loops   *run.Metrics
	applied prometheus.Counter
	dropped *prometheus.CounterVec
}

// NewReconciler returns a Reconciler and registers its metrics with reg.
func NewReconciler(st ReconcileStore, cfg ReconcilerConfig, log *slog.Logger, loops *run.Metrics, reg prometheus.Registerer) *Reconciler {
	if cfg.MaxBatches <= 0 {
		cfg.MaxBatches = 10
	}
	r := &Reconciler{
		st: st, cfg: cfg, log: log, loops: loops,
		applied: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "notif_receipts_reconciled_total",
			Help: "Parked receipts applied by the reconciler.",
		}),
		dropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_receipts_dropped_total",
			Help: "Parked receipts dropped unmatched after RECEIPT_MAX_AGE, by provider.",
		}, []string{"provider"}),
	}
	reg.MustRegister(r.applied, r.dropped)
	return r
}

// Run reconciles every cfg.Every until ctx is done.
func (r *Reconciler) Run(ctx context.Context) error {
	return run.Every(ctx, "reconciler", r.cfg.Every, r.log, r.loops, r.Pass)
}

// Pass works through parked receipts, a batch per transaction, until a batch
// comes back short or MaxBatches is reached.
func (r *Reconciler) Pass(ctx context.Context) error {
	for range r.cfg.MaxBatches {
		s, err := r.st.ReconcilePending(ctx, r.cfg.Batch, r.cfg.MaxAge)
		if err != nil {
			return fmt.Errorf("reconcile: %w", err)
		}
		r.applied.Add(float64(s.Applied))
		for p, n := range s.Dropped {
			r.dropped.WithLabelValues(p).Add(float64(n))
			r.log.WarnContext(ctx, "dropped unmatched receipts", slog.String("provider", p), slog.Int("count", n))
		}
		if s.Seen < r.cfg.Batch {
			return nil
		}
	}
	return nil
}
