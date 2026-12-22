// Package dispatch is the transactional send path (PLAN §8, sequence diagram A
// in §24.8, amendment A8): validate, check idempotency, decide each channel,
// commit the notification and its deliveries in one transaction, then enqueue.
//
// Postgres is the truth. The commit happens before the 202 and before anything
// is written to Redis; if Redis is down the request still succeeds and the
// sweeper enqueues later.
package dispatch

import (
	"context"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/queue"
)

// Tx is the work done inside the accept transaction. *postgres.Tx satisfies it.
type Tx interface {
	// InsertNotification inserts n, or reports the notification that already
	// holds its idempotency key (inserted = false).
	InsertNotification(ctx context.Context, n *domain.Notification) (inserted bool, existing domain.IdempotencyRecord, err error)
	UpsertUser(ctx context.Context, u domain.User) (domain.User, error)
	RecipientState(ctx context.Context, userID, category string) (domain.RecipientState, error)
	InsertDeliveries(ctx context.Context, ds []domain.Delivery) error
	SaveResponse(ctx context.Context, id uuid.UUID, body []byte) error
}

// TxRunner runs fn in one transaction: commit if it returns nil, roll back
// otherwise.
//
// *postgres.Store has WithTx(ctx, func(*postgres.Tx) error), which Go won't
// accept as a TxRunner even though *postgres.Tx implements Tx: function types
// don't convert by their parameters' interfaces (Go has no variance). cmd/api
// bridges it with a three-line closure, which keeps this package free of any
// store import and lets unit tests pass a fake.
type TxRunner func(ctx context.Context, fn func(Tx) error) error

// Store is what dispatch reads and writes outside the transaction.
type Store interface {
	// FindByIdempotencyKey is the fast path: a retry is answered without
	// opening a transaction.
	FindByIdempotencyKey(ctx context.Context, clientID uuid.UUID, key string) (domain.IdempotencyRecord, bool, error)
	MarkEnqueued(ctx context.Context, ids []uuid.UUID) error
}

// Enqueuer writes delivery IDs to Redis. *queue.Queue satisfies it.
type Enqueuer interface {
	Enqueue(ctx context.Context, items []queue.Item) error
	Delay(ctx context.Context, items []queue.DelayedItem) error
}

// Catalog answers "what does accepting a send of this template need to
// know?". *template.Catalog satisfies it (cached for a few seconds).
type Catalog interface {
	Meta(ctx context.Context, key string) (domain.TemplateMeta, error)
}
