package dispatch

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/queue"
)

// RedriveStore moves a FAILED delivery back to PENDING. *postgres.Store
// satisfies it.
type RedriveStore interface {
	// Redrive returns domain.ErrNotFound or domain.ErrConflict (not FAILED).
	Redrive(ctx context.Context, id uuid.UUID) (domain.QueuedRef, error)
	MarkEnqueued(ctx context.Context, ids []uuid.UUID) error
}

// Redriver retries dead letters (POST /admin/deliveries/{id}/retry). Like a
// send, it commits first and enqueues after; a failed enqueue is left to the
// sweeper's R1.
type Redriver struct {
	store RedriveStore
	queue Enqueuer
	log   *slog.Logger
}

// NewRedriver returns a Redriver. It panics on a nil dependency.
func NewRedriver(st RedriveStore, q Enqueuer, log *slog.Logger) *Redriver {
	if st == nil || q == nil || log == nil {
		panic("dispatch.NewRedriver: nil dependency")
	}
	return &Redriver{store: st, queue: q, log: log}
}

// Redrive moves the FAILED delivery id back to PENDING and enqueues it.
// Errors: domain.ErrNotFound, domain.ErrConflict, or a store error.
func (r *Redriver) Redrive(ctx context.Context, id uuid.UUID) error {
	ref, err := r.store.Redrive(ctx, id)
	if err != nil {
		return fmt.Errorf("redrive: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), enqueueTimeout)
	defer cancel()
	item := queue.Item{Stream: queue.StreamFor(ref.Channel, ref.Priority), DeliveryID: ref.ID}
	if err := r.queue.Enqueue(ctx, []queue.Item{item}); err != nil {
		r.log.Warn("redrive enqueue deferred; the sweeper will enqueue",
			slog.String(logging.KeyDeliveryID, id.String()), logging.Err(err))
		return nil
	}
	if err := r.store.MarkEnqueued(ctx, []uuid.UUID{ref.ID}); err != nil {
		r.log.Warn("mark enqueued failed; the sweeper will re-add the entry",
			slog.String(logging.KeyDeliveryID, id.String()), logging.Err(err))
	}
	return nil
}
