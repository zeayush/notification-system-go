package fanout

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/platform/run"
	"github.com/zeayush/notification-system-go/internal/queue"
)

// PlannerConfig tunes the planner.
type PlannerConfig struct {
	Chunk int           // users per chunk (1,000)
	Poll  time.Duration // how often to look for due broadcasts (1s)
}

// FanoutEnqueuer writes chunk entries. *queue.Queue satisfies it.
type FanoutEnqueuer interface {
	EnqueueFanout(ctx context.Context, items []queue.FanoutItem) error
}

// Planner splits due broadcasts into chunks (A19).
type Planner struct {
	runPlan PlanRunner
	store   PlannerStore
	queue   FanoutEnqueuer
	cfg     PlannerConfig
	log     *slog.Logger
	loops   *run.Metrics
	metrics *Metrics
}

// NewPlanner returns a Planner. It panics on a nil dependency or a bad config.
func NewPlanner(runPlan PlanRunner, st PlannerStore, q FanoutEnqueuer, cfg PlannerConfig,
	log *slog.Logger, loops *run.Metrics, m *Metrics,
) *Planner {
	if runPlan == nil || st == nil || q == nil || log == nil || loops == nil || m == nil {
		panic("fanout.NewPlanner: nil dependency")
	}
	if cfg.Chunk < 1 || cfg.Poll <= 0 {
		panic(fmt.Sprintf("fanout.NewPlanner: invalid config %+v", cfg))
	}
	return &Planner{
		runPlan: runPlan, store: st, queue: q, cfg: cfg,
		log: log.With(slog.String("loop", "planner")), loops: loops, metrics: m,
	}
}

// Run plans every cfg.Poll until ctx is done.
func (p *Planner) Run(ctx context.Context) error {
	return run.Every(ctx, "planner", p.cfg.Poll, p.log, p.loops, p.Pass)
}

// Pass plans due broadcasts until none is left.
func (p *Planner) Pass(ctx context.Context) error {
	for ctx.Err() == nil {
		found, err := p.planOne(ctx)
		if err != nil || !found {
			return err
		}
	}
	return nil
}

// planOne plans the oldest due broadcast in one transaction: its chunk
// boundaries, the chunk rows and FANNING_OUT commit together or not at all
// (A19), so a crash leaves it ACCEPTED with no chunks and the next pass starts
// over. The q:fanout entries are written after the commit, never inside it (a
// chunk worker could read one before its row is visible); if that write is
// lost, the sweeper's R6 writes them.
func (p *Planner) planOne(ctx context.Context) (bool, error) {
	var (
		id     uuid.UUID
		chunks []domain.Chunk
	)
	found, err := p.runPlan(ctx, func(tx PlanTx, n domain.Notification) error {
		id, chunks = n.ID, nil
		if n.Audience == nil {
			return errors.New("broadcast has no audience")
		}
		cs, err := tx.Boundaries(ctx, *n.Audience, p.cfg.Chunk)
		if err != nil {
			return err
		}
		if len(cs) == 0 { // nobody matches: nothing to send, done at once
			_, err := tx.SetStatus(ctx, n.ID, domain.NotificationAccepted, domain.NotificationDispatched)
			return err
		}
		if err := tx.InsertChunks(ctx, n.ID, cs); err != nil {
			return err
		}
		if _, err := tx.SetStatus(ctx, n.ID, domain.NotificationAccepted, domain.NotificationFanningOut); err != nil {
			return err
		}
		chunks = cs
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("plan broadcast %s: %w", id, err)
	}
	if !found {
		return false, nil
	}
	p.metrics.planned.Inc()
	p.log.InfoContext(ctx, "broadcast planned", slog.String("notification_id", id.String()), slog.Int("chunks", len(chunks)))
	if len(chunks) == 0 {
		return true, nil
	}

	items := make([]queue.FanoutItem, len(chunks))
	refs := make([]domain.ChunkRef, len(chunks))
	for i, c := range chunks {
		items[i] = queue.FanoutItem{NotificationID: id, ChunkNo: c.No}
		refs[i] = domain.ChunkRef{NotificationID: id, ChunkNo: c.No}
	}
	if err := p.queue.EnqueueFanout(ctx, items); err != nil {
		p.log.WarnContext(ctx, "fanout enqueue failed; the sweeper will enqueue the chunks",
			slog.String("notification_id", id.String()), logging.Err(err))
		return true, nil
	}
	if err := p.store.MarkChunksFanoutEnqueued(ctx, refs); err != nil {
		p.log.WarnContext(ctx, "mark chunks enqueued failed; the sweeper will re-add them",
			slog.String("notification_id", id.String()), logging.Err(err))
	}
	return true, nil
}
