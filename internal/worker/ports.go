// Package worker sends deliveries: per (channel, priority) pools that read a
// stream, claim rows, render, send and record outcomes, plus the repair
// sweeper that rebuilds lost queue state from Postgres (PLAN §10, §24.6).
//
// The guarantees, and where each is enforced:
//   - At-least-once: an entry is acked only after its outcome is durable
//     (writer.go); anything lost in between is re-queued by the sweeper.
//   - No send before its time: the claim refuses rows that aren't due (A2).
//   - A late worker can't overwrite a newer attempt: outcomes are fenced by
//     the attempt number (A1).
//   - Redis is disposable: the sweeper rebuilds it from Postgres (A3).
//
// It depends on small interfaces, declared here and satisfied by
// *postgres.Store and *queue.Queue, so the pool logic is testable with fakes.
package worker

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/queue"
	"github.com/zeayush/notification-system-go/internal/template"
)

type deliveryStore interface {
	// ClaimBatch moves due rows to SENDING and returns them with everything a send needs.
	ClaimBatch(ctx context.Context, ids []uuid.UUID, lease, skew time.Duration) ([]domain.ClaimedDelivery, error)
	// ApplyOutcomes persists outcomes whose fencing token still matches (A1) and returns their IDs.
	ApplyOutcomes(ctx context.Context, outs []domain.Outcome) (applied []uuid.UUID, err error)
}

type streams interface {
	Read(ctx context.Context, stream, group, consumer string, n int, block time.Duration) ([]queue.Msg, error)
	Reclaim(ctx context.Context, stream, group, consumer string, minIdle time.Duration, n int) ([]queue.Msg, error)
	AckDel(ctx context.Context, stream, group string, ids []string) error
	Delay(ctx context.Context, items []queue.DelayedItem) error
}

type renderer interface {
	Render(ctx context.Context, ref domain.TemplateRef, v template.Vars) (template.Rendered, error)
}

// processor is what a pool's senders run; *Processor in production.
type processor interface {
	Process(ctx context.Context, d domain.ClaimedDelivery) domain.Outcome
}

// Builder turns a claimed delivery and its rendered content into a provider
// message. BaseBuilder is the channel-agnostic mapping; Days 5–7 add
// tracking-aware builders that call it first.
type Builder interface {
	Build(d domain.ClaimedDelivery, r template.Rendered) (provider.Message, error)
}

// MetaFunc supplies per-delivery template metadata (the unsubscribe URL, Day 5).
type MetaFunc func(d domain.ClaimedDelivery) template.MetaVars

// NoMeta is the MetaFunc until tracking exists: the delivery ID only, and no
// unsubscribe URL, which hides the layout's unsubscribe link.
func NoMeta(d domain.ClaimedDelivery) template.MetaVars {
	return template.MetaVars{DeliveryID: d.ID.String()}
}

type sweepStore interface {
	// TryAdvisoryLock holds key on a dedicated connection until unlock (A9).
	TryAdvisoryLock(ctx context.Context, key int64) (unlock func(), ok bool, err error)
	// NeverEnqueued is R1.
	NeverEnqueued(ctx context.Context, grace time.Duration, limit int) ([]domain.QueuedRef, error)
	// ExpireLeases is R2.
	ExpireLeases(ctx context.Context, limit int) ([]domain.QueuedRef, error)
	// PromoteScheduled is R3.
	PromoteScheduled(ctx context.Context, horizon time.Duration, limit int) ([]domain.QueuedRef, error)
	// ActivePage is R4, the rebuild.
	ActivePage(ctx context.Context, after *domain.QueuedRef, limit int) ([]domain.QueuedRef, error)
	// Stale is R5.
	Stale(ctx context.Context, staleAfter time.Duration, limit int) ([]domain.QueuedRef, error)
	MarkEnqueued(ctx context.Context, ids []uuid.UUID) error

	// Broadcast chunks (A4). UnenqueuedChunks is R6.
	UnenqueuedChunks(ctx context.Context, grace, requeueAfter time.Duration, limit int) ([]domain.ChunkRef, error)
	MarkChunksFanoutEnqueued(ctx context.Context, refs []domain.ChunkRef) error
	// CommittedChunks is R7; ChunkPending and FinishChunk complete it.
	CommittedChunks(ctx context.Context, grace time.Duration, limit int) ([]domain.ChunkRef, error)
	ChunkPending(ctx context.Context, ref domain.ChunkRef) ([]domain.QueuedRef, error)
	FinishChunk(ctx context.Context, id uuid.UUID, chunkNo int) (dispatched bool, err error)
	// PendingChunks is the chunk half of the R4 rebuild.
	PendingChunks(ctx context.Context, after *domain.ChunkRef, limit int) ([]domain.ChunkRef, error)
}

type sweepQueue interface {
	Enqueue(ctx context.Context, items []queue.Item) error
	EnqueueFanout(ctx context.Context, items []queue.FanoutItem) error
	Delay(ctx context.Context, items []queue.DelayedItem) error
	Epoch(ctx context.Context) (epoch string, ok bool, err error)
	InitEpoch(ctx context.Context, candidate string) (string, error)
}
