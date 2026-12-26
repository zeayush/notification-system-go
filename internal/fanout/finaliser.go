package fanout

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/run"
)

// FinaliserConfig tunes the finaliser.
type FinaliserConfig struct {
	LockKey     int64         // postgres.LockCompletion, passed in so this package needn't import the store
	Interval    time.Duration // between passes (10s)
	CancelBatch int           // deliveries cancelled per statement (10,000)
	Pause       time.Duration // between cancel batches, so a big cancel doesn't flood the WAL
}

// Finaliser makes the slow, periodic broadcast transitions (PLAN §24.7). One
// replica runs it at a time, under an advisory lock.
type Finaliser struct {
	store   FinaliserStore
	cfg     FinaliserConfig
	log     *slog.Logger
	loops   *run.Metrics
	metrics *Metrics
}

// NewFinaliser returns a Finaliser. It panics on a nil dependency or a bad config.
func NewFinaliser(st FinaliserStore, cfg FinaliserConfig, log *slog.Logger, loops *run.Metrics, m *Metrics) *Finaliser {
	if st == nil || log == nil || loops == nil || m == nil {
		panic("fanout.NewFinaliser: nil dependency")
	}
	if cfg.Interval <= 0 || cfg.CancelBatch < 1 || cfg.Pause < 0 {
		panic(fmt.Sprintf("fanout.NewFinaliser: invalid config %+v", cfg))
	}
	return &Finaliser{store: st, cfg: cfg, log: log.With(slog.String("loop", "finaliser")), loops: loops, metrics: m}
}

// Run runs a pass every cfg.Interval until ctx is done.
func (f *Finaliser) Run(ctx context.Context) error {
	return run.Every(ctx, "finaliser", f.cfg.Interval, f.log, f.loops, f.Pass)
}

// cancellingPage bounds how many cancelling broadcasts one pass works on.
const cancellingPage = 100

// Pass does the following, if no other replica holds the lock:
//
//  1. Cancel: for each CANCELLING broadcast, cancel its unsent deliveries in
//     batches until none is left, then CANCELLING → CANCELLED once no
//     delivery is active (SENDING ones finish first). Why no chunk can insert
//     rows behind the last batch is A7: see postgres.Store.CommitChunk.
//  2. FANNING_OUT with every chunk ENQUEUED → DISPATCHED: the fallback for a
//     worker that died before FinishChunk, or two last chunks finishing at once.
//  3. DISPATCHED with no active delivery → COMPLETED.
func (f *Finaliser) Pass(ctx context.Context) error {
	unlock, ok, err := f.store.TryAdvisoryLock(ctx, f.cfg.LockKey)
	if err != nil {
		return fmt.Errorf("finaliser lock: %w", err)
	}
	if !ok {
		return nil
	}
	defer unlock()

	ids, err := f.store.Cancelling(ctx, cancellingPage)
	if err != nil {
		return fmt.Errorf("finaliser: %w", err)
	}
	for _, id := range ids {
		var total int64
		for {
			n, err := f.store.CancelPendingBatch(ctx, id, f.cfg.CancelBatch)
			if err != nil {
				return fmt.Errorf("finaliser cancel %s: %w", id, err)
			}
			total += n
			if n < int64(f.cfg.CancelBatch) {
				break
			}
			if !sleep(ctx, f.cfg.Pause) {
				return ctx.Err()
			}
		}
		done, err := f.store.MarkCancelled(ctx, id)
		if err != nil {
			return fmt.Errorf("finaliser cancel %s: %w", id, err)
		}
		if done {
			f.metrics.finalised.WithLabelValues(string(domain.NotificationCancelled)).Inc()
		}
		if total > 0 || done {
			f.log.InfoContext(ctx, "broadcast cancelling", slog.String("notification_id", id.String()),
				slog.Int64("cancelled", total), slog.Bool("done", done))
		}
	}

	res, err := f.store.Finalise(ctx)
	if err != nil {
		return fmt.Errorf("finaliser: %w", err)
	}
	f.metrics.finalised.WithLabelValues(string(domain.NotificationDispatched)).Add(float64(res.Dispatched))
	f.metrics.finalised.WithLabelValues(string(domain.NotificationCompleted)).Add(float64(res.Completed))
	return nil
}
