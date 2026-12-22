// Package receipts applies everything that happens to a delivery after SENT:
// opens, clicks and unsubscribes (Day 5), push receipts (Day 6) and SMS
// delivery reports (Day 7). Every status change is rank-guarded, so receipts
// may arrive in any order and any number of times; one that arrives while a
// worker still owns the row is parked for the reconciler (A22).
package receipts

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Store is what the service needs from Postgres (*postgres.Store).
type Store interface {
	// AdvanceByID moves delivery id to `to` if that is ahead of its status,
	// and records ev unless the delivery doesn't exist.
	AdvanceByID(ctx context.Context, id uuid.UUID, to domain.Status, ev domain.Event) (domain.Advance, error)
	// AdvanceByProviderMsg is AdvanceByID keyed by the provider's message ID.
	AdvanceByProviderMsg(ctx context.Context, provider, msgID string, to domain.Status, ev domain.Event) (domain.Advance, error)
	// Park keeps a receipt that arrived before the worker's outcome (A22).
	Park(ctx context.Context, r domain.PendingReceipt) error
	// Unsubscribe turns off the delivery's (category, channel) for its user
	// and records ev. A mandatory category is a *domain.ValidationError.
	Unsubscribe(ctx context.Context, deliveryID uuid.UUID, ev domain.Event) error
}

// ReconcileStore is what the reconciler needs (*postgres.Store).
type ReconcileStore interface {
	// ReconcilePending applies up to batch parked receipts; unmatched ones
	// older than maxAge are dropped.
	ReconcilePending(ctx context.Context, batch int, maxAge time.Duration) (domain.ReconcileStats, error)
}
