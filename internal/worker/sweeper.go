package worker

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/run"
	"github.com/zeayush/notification-system-go/internal/queue"
)

// SweepConfig configures the sweeper.
type SweepConfig struct {
	// LockKey is the advisory lock that makes one replica sweep at a time
	// (postgres.LockSweeper; passed in so this package needn't import the store).
	LockKey      int64
	Interval     time.Duration
	EnqueueGrace time.Duration // R1
	Horizon      time.Duration // R3
	StaleAfter   time.Duration // R5
	Batch        int
	PassBudget   int
}

// Sweeper rebuilds lost queue state from Postgres (PLAN §10 as redesigned by
// A3). It is what makes Redis disposable.
//
// Every rule is "make sure an entry exists", never "move this row on the
// assumption that nothing else will", so a pass is idempotent: running it
// twice, or on two replicas at once, may add duplicate entries (which the
// claim makes harmless) but never a wrong state.
type Sweeper struct {
	store   sweepStore
	queue   sweepQueue
	cfg     SweepConfig
	log     *slog.Logger
	metrics *Metrics
	loops   *run.Metrics
}

// NewSweeper returns a Sweeper. It panics on missing dependencies.
func NewSweeper(st sweepStore, q sweepQueue, cfg SweepConfig, log *slog.Logger, m *Metrics, loops *run.Metrics) *Sweeper {
	if st == nil || q == nil || log == nil || m == nil || loops == nil {
		panic("worker.NewSweeper: nil dependency")
	}
	if cfg.Batch < 1 || cfg.PassBudget < cfg.Batch {
		panic(fmt.Sprintf("worker.NewSweeper: invalid config %+v", cfg))
	}
	return &Sweeper{store: st, queue: q, cfg: cfg, log: log.With(slog.String("loop", "sweeper")), metrics: m, loops: loops}
}

// Run sweeps every Interval until ctx is cancelled.
func (s *Sweeper) Run(ctx context.Context) error {
	return run.Every(ctx, "sweeper", s.cfg.Interval, s.log, s.loops, s.Pass)
}

// rule is one repair rule: fetch returns up to limit rows to (re)queue, and
// mark says whether to set enqueued_at afterwards (rules whose own UPDATE
// already set it don't).
type rule struct {
	name  string
	fetch func(ctx context.Context, limit int) ([]domain.QueuedRef, error)
	mark  bool
}

// Pass runs one sweep: the R4 rebuild if Redis lost its data, then R2, R1,
// R3 and R5 within PassBudget rows.
func (s *Sweeper) Pass(ctx context.Context) error {
	unlock, ok, err := s.store.TryAdvisoryLock(ctx, s.cfg.LockKey)
	if err != nil {
		return fmt.Errorf("sweeper lock: %w", err)
	}
	if !ok {
		return nil // another replica is sweeping
	}
	defer unlock()

	_, present, err := s.queue.Epoch(ctx)
	if err != nil {
		return fmt.Errorf("sweeper: %w", err) // Redis down: nothing to repair into
	}
	if !present {
		if err := s.rebuild(ctx); err != nil {
			return err
		}
	}

	budget := s.cfg.PassBudget
	for _, r := range []rule{
		// R2 before R1, so rows whose lease expired are re-queued this pass.
		{name: "R2_expired_lease", fetch: s.store.ExpireLeases, mark: true},
		{name: "R1_never_enqueued", fetch: func(ctx context.Context, n int) ([]domain.QueuedRef, error) {
			return s.store.NeverEnqueued(ctx, s.cfg.EnqueueGrace, n)
		}, mark: true},
		{name: "R3_promote_scheduled", fetch: func(ctx context.Context, n int) ([]domain.QueuedRef, error) {
			return s.store.PromoteScheduled(ctx, s.cfg.Horizon, n)
		}, mark: true},
		// Stale's UPDATE already bumped enqueued_at.
		{name: "R5_stale", fetch: func(ctx context.Context, n int) ([]domain.QueuedRef, error) {
			return s.store.Stale(ctx, s.cfg.StaleAfter, n)
		}},
	} {
		n, err := s.apply(ctx, r, budget)
		if err != nil {
			return err
		}
		budget -= n
	}
	return nil
}

// apply runs r page by page until a short page or the budget is spent, and
// returns how many rows it requeued. Each page is requeued before the next is
// fetched: R1 is a plain SELECT and only MarkEnqueued moves it forward.
func (s *Sweeper) apply(ctx context.Context, r rule, budget int) (int, error) {
	total := 0
	for budget-total > 0 {
		limit := min(s.cfg.Batch, budget-total)
		refs, err := r.fetch(ctx, limit)
		if err != nil {
			return total, fmt.Errorf("sweeper %s: %w", r.name, err)
		}
		if err := s.requeue(ctx, refs); err != nil {
			return total, fmt.Errorf("sweeper %s: %w", r.name, err)
		}
		if r.mark && len(refs) > 0 {
			if err := s.store.MarkEnqueued(ctx, refIDs(refs)); err != nil {
				return total, fmt.Errorf("sweeper %s: %w", r.name, err)
			}
		}
		total += len(refs)
		if len(refs) > 0 {
			s.metrics.sweepRepairs.WithLabelValues(r.name).Add(float64(len(refs)))
			s.log.InfoContext(ctx, "requeued", slog.String("rule", r.name), slog.Int("deliveries", len(refs)))
		}
		if len(refs) < limit {
			break
		}
	}
	return total, nil
}

// rebuild is R4: every PENDING and RETRY row back into Redis, due rows onto
// their stream and the rest into the delayed set, then the epoch.
//
// It isn't budgeted: the epoch may only be set once the whole rebuild is done
// (queue.InitEpoch explains why), and a rebuild resumed across passes would
// need its own detection of a second wipe in between. Pages are keyset scans
// of Batch rows, so each query is cheap, and pools keep running meanwhile.
func (s *Sweeper) rebuild(ctx context.Context) error {
	start := time.Now()
	s.log.WarnContext(ctx, "queue epoch missing: Redis is new or lost its data; rebuilding from Postgres")
	var (
		after *domain.QueuedRef
		total int
	)
	for {
		page, err := s.store.ActivePage(ctx, after, s.cfg.Batch)
		if err != nil {
			return fmt.Errorf("sweeper rebuild: %w", err)
		}
		if err := s.requeue(ctx, page); err != nil {
			return fmt.Errorf("sweeper rebuild: %w", err)
		}
		total += len(page)
		if len(page) < s.cfg.Batch {
			break
		}
		after = &page[len(page)-1]
	}
	epoch, err := s.queue.InitEpoch(ctx, uuid.NewString())
	if err != nil {
		return fmt.Errorf("sweeper rebuild: %w", err)
	}
	s.metrics.rebuilds.Inc()
	s.metrics.sweepRepairs.WithLabelValues("R4_rebuild").Add(float64(total))
	s.log.WarnContext(ctx, "queues rebuilt", slog.Int("deliveries", total),
		slog.Duration("took", time.Since(start)), slog.String("epoch", epoch))
	return nil
}

// requeue puts due rows on their stream and future ones in the delayed set at
// their not-before time (A2). Due was computed by the database (A11).
func (s *Sweeper) requeue(ctx context.Context, refs []domain.QueuedRef) error {
	var (
		now   []queue.Item
		later []queue.DelayedItem
	)
	for _, r := range refs {
		it := queue.Item{Stream: queue.StreamFor(r.Channel, r.Priority), DeliveryID: r.ID}
		if r.Due {
			now = append(now, it)
		} else {
			later = append(later, queue.DelayedItem{Item: it, Due: r.NotBefore})
		}
	}
	if len(now) > 0 {
		if err := s.queue.Enqueue(ctx, now); err != nil {
			return fmt.Errorf("enqueue: %w", err)
		}
	}
	if len(later) > 0 {
		if err := s.queue.Delay(ctx, later); err != nil {
			return fmt.Errorf("delay: %w", err)
		}
	}
	return nil
}

func refIDs(refs []domain.QueuedRef) []uuid.UUID {
	ids := make([]uuid.UUID, len(refs))
	for i, r := range refs {
		ids[i] = r.ID
	}
	return ids
}
