// Package fanout is the broadcast path (PLAN §9, A4, A7, A19): accept one row,
// split the audience into chunks, expand each chunk into deliveries, and move
// the broadcast through
//
//	ACCEPTED → FANNING_OUT → DISPATCHED → COMPLETED, or → CANCELLING → CANCELLED.
//
// Each chunk moves PENDING → COMMITTED → ENQUEUED, and every step is
// idempotent, so a crash anywhere is repaired by re-running the step (the
// chunk worker's reclaimer, or the sweeper's rules R6 and R7).
package fanout

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/queue"
)

// PlanTx is the work done inside the planning transaction (A19). *postgres.Tx
// satisfies it.
type PlanTx interface {
	Boundaries(ctx context.Context, a domain.Audience, size int) ([]domain.Chunk, error)
	InsertChunks(ctx context.Context, id uuid.UUID, cs []domain.Chunk) error
	SetStatus(ctx context.Context, id uuid.UUID, from, to domain.NotificationStatus) (bool, error)
}

// PlanRunner claims one due ACCEPTED broadcast (FOR UPDATE SKIP LOCKED) and
// runs fn in that transaction, committing if fn returns nil. found is false
// when nothing is due. cmd/worker bridges postgres.Store.WithPlan, as cmd/api
// does for dispatch.TxRunner.
type PlanRunner func(ctx context.Context, fn func(tx PlanTx, n domain.Notification) error) (found bool, err error)

// Store is the API side's view of the store.
type Store interface {
	FindByIdempotencyKey(ctx context.Context, clientID uuid.UUID, key string) (domain.IdempotencyRecord, bool, error)
	// CreateBroadcast inserts n with its response body, or reports the
	// notification that already holds the key (inserted = false).
	CreateBroadcast(ctx context.Context, n *domain.Notification, body []byte) (inserted bool, existing domain.IdempotencyRecord, err error)
	Progress(ctx context.Context, id uuid.UUID, clientID *uuid.UUID) (domain.BroadcastProgress, error)
	RequestCancel(ctx context.Context, id uuid.UUID) (domain.NotificationStatus, error)
}

// PlannerStore is what the planner needs outside its transaction.
type PlannerStore interface {
	MarkChunksFanoutEnqueued(ctx context.Context, refs []domain.ChunkRef) error
}

// ChunkStore is what a chunk worker reads and writes.
type ChunkStore interface {
	Broadcast(ctx context.Context, id uuid.UUID, clientID *uuid.UUID) (domain.Notification, error)
	Chunk(ctx context.Context, ref domain.ChunkRef) (domain.Chunk, error)
	ChunkRecipients(ctx context.Context, n domain.Notification, c domain.Chunk) ([]domain.ChunkRecipient, error)
	CommitChunk(ctx context.Context, id uuid.UUID, chunkNo int, ds []domain.Delivery) (domain.ChunkCommit, error)
	FinishChunk(ctx context.Context, id uuid.UUID, chunkNo int) (dispatched bool, err error)
}

// FinaliserStore is what the finaliser reads and writes.
type FinaliserStore interface {
	TryAdvisoryLock(ctx context.Context, key int64) (unlock func(), ok bool, err error)
	Cancelling(ctx context.Context, limit int) ([]uuid.UUID, error)
	CancelPendingBatch(ctx context.Context, id uuid.UUID, limit int) (int64, error)
	MarkCancelled(ctx context.Context, id uuid.UUID) (bool, error)
	Finalise(ctx context.Context) (domain.Finalised, error)
}

// Catalog answers template questions. *template.Catalog satisfies it.
type Catalog interface {
	// Meta is the active version, for accepting a broadcast.
	Meta(ctx context.Context, key string) (domain.TemplateMeta, error)
	// Version is the pinned version, for expanding its chunks: a template
	// published mid-broadcast must not change later chunks' channels (PLAN §22).
	Version(ctx context.Context, key string, version int) (domain.TemplateMeta, error)
}

// FanoutQueue writes and reads StreamFanout. *queue.Queue satisfies it.
type FanoutQueue interface {
	EnqueueFanout(ctx context.Context, items []queue.FanoutItem) error
	ReadFanout(ctx context.Context, consumer string, n int, block time.Duration) ([]queue.FanoutMsg, error)
	ReclaimFanout(ctx context.Context, consumer string, minIdle time.Duration, n int) ([]queue.FanoutMsg, error)
	AckFanout(ctx context.Context, streamID string) error
	Enqueue(ctx context.Context, items []queue.Item) error
}

// Waiter holds chunk workers while the bulk streams are too deep.
// *queue.Watermark satisfies it.
type Waiter interface {
	Wait(ctx context.Context) (time.Duration, error)
}
