package worker

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/zeayush/notification-system-go/internal/platform/run"
)

type retentionStore interface {
	TryAdvisoryLock(ctx context.Context, key int64) (unlock func(), ok bool, err error)
	MaintenanceDue(ctx context.Context, job string, every time.Duration) (bool, error)
	MarkMaintenance(ctx context.Context, job string) error
	EventsBoundary(ctx context.Context, age time.Duration) (int64, error)
	DeleteEvents(ctx context.Context, boundary int64, batch int) (int64, error)
	DeleteReceipts(ctx context.Context, age time.Duration, batch int) (int64, error)
	ClearResponses(ctx context.Context, age time.Duration, batch int) (int64, error)
}

// RetentionConfig configures the retention job.
type RetentionConfig struct {
	// LockKey (postgres.LockRetention) and Job (postgres.JobRetention) are
	// passed in so this package needn't import the store.
	LockKey int64
	Job     string
	// Check is how often to ask whether a run is due; Every is how often one
	// runs (daily), counted from the last finished run in the database.
	Check, Every time.Duration
	// How long each kind of row is kept.
	Events, Receipts, Responses time.Duration
	// Batch rows per statement, and a Pause between statements so a run
	// never floods the WAL or starves foreground queries.
	Batch int
	Pause time.Duration
}

// Retention keeps the event log and the idempotency data bounded (PLAN §6).
type Retention struct {
	st      retentionStore
	cfg     RetentionConfig
	log     *slog.Logger
	loops   *run.Metrics
	removed *prometheus.CounterVec
}

// NewRetention returns a Retention and registers its metric with reg.
func NewRetention(st retentionStore, cfg RetentionConfig, log *slog.Logger, loops *run.Metrics, reg prometheus.Registerer) *Retention {
	if st == nil || log == nil || loops == nil || reg == nil {
		panic("worker.NewRetention: nil dependency")
	}
	if cfg.Batch < 1 || cfg.Check <= 0 || cfg.Every <= 0 || cfg.Job == "" {
		panic(fmt.Sprintf("worker.NewRetention: invalid config %+v", cfg))
	}
	r := &Retention{
		st: st, cfg: cfg, log: log.With(slog.String("loop", "retention")), loops: loops,
		removed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_retention_rows_total",
			Help: "Rows removed or cleared by the retention job, by kind (events, receipts, responses).",
		}, []string{"kind"}),
	}
	reg.MustRegister(r.removed)
	return r
}

// Run checks every cfg.Check whether a run is due, until ctx is done.
func (r *Retention) Run(ctx context.Context) error {
	return run.Every(ctx, "retention", r.cfg.Check, r.log, r.loops, r.Pass)
}

// Pass runs retention if it is due and no other replica is running it. It
// is marked done only when every step finished, so an interrupted run is
// picked up at the next check.
func (r *Retention) Pass(ctx context.Context) error {
	unlock, ok, err := r.st.TryAdvisoryLock(ctx, r.cfg.LockKey)
	if err != nil {
		return fmt.Errorf("retention lock: %w", err)
	}
	if !ok {
		return nil
	}
	defer unlock()
	due, err := r.st.MaintenanceDue(ctx, r.cfg.Job, r.cfg.Every)
	if err != nil || !due {
		return err
	}

	start := time.Now()
	boundary, err := r.st.EventsBoundary(ctx, r.cfg.Events)
	if err != nil {
		return fmt.Errorf("retention: %w", err)
	}
	steps := []struct {
		kind string
		fn   func(ctx context.Context) (int64, error)
	}{
		{"events", func(ctx context.Context) (int64, error) { return r.st.DeleteEvents(ctx, boundary, r.cfg.Batch) }},
		{"receipts", func(ctx context.Context) (int64, error) { return r.st.DeleteReceipts(ctx, r.cfg.Receipts, r.cfg.Batch) }},
		{"responses", func(ctx context.Context) (int64, error) {
			return r.st.ClearResponses(ctx, r.cfg.Responses, r.cfg.Batch)
		}},
	}
	attrs := []any{slog.Duration("took", 0)}
	for _, s := range steps {
		total, err := r.drain(ctx, s.kind, s.fn)
		if err != nil {
			return fmt.Errorf("retention %s: %w", s.kind, err)
		}
		attrs = append(attrs, slog.Int64(s.kind, total))
	}
	if err := r.st.MarkMaintenance(ctx, r.cfg.Job); err != nil {
		return fmt.Errorf("retention: %w", err)
	}
	attrs[0] = slog.Duration("took", time.Since(start))
	r.log.InfoContext(ctx, "retention done", attrs...)
	return nil
}

// drain runs fn until a batch comes back short, pausing between batches.
func (r *Retention) drain(ctx context.Context, kind string, fn func(context.Context) (int64, error)) (int64, error) {
	var total int64
	for {
		n, err := fn(ctx)
		if err != nil {
			return total, err
		}
		total += n
		r.removed.WithLabelValues(kind).Add(float64(n))
		if n < int64(r.cfg.Batch) {
			return total, nil
		}
		if !sleep(ctx, r.cfg.Pause) {
			return total, ctx.Err()
		}
	}
}
