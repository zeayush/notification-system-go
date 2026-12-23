package domain

import (
	"time"

	"github.com/google/uuid"
)

// EventType is the type of an entry in the append-only delivery_events trail.
type EventType string

// Event types.
const (
	EventSent             EventType = "sent"
	EventAttemptFailed    EventType = "attempt_failed"
	EventRetryScheduled   EventType = "retry_scheduled"
	EventFailed           EventType = "failed"
	EventSkipped          EventType = "skipped"
	EventDelivered        EventType = "delivered"
	EventOpened           EventType = "opened"
	EventClicked          EventType = "clicked"
	EventUnsubscribed     EventType = "unsubscribed"
	EventExpired          EventType = "expired"
	EventCancelled        EventType = "cancelled"
	EventFailover         EventType = "failover"
	EventTokenInvalidated EventType = "token_invalidated"
	// EventRedriven records an operator moving a FAILED delivery back to
	// PENDING (POST /admin/deliveries/{id}/retry).
	EventRedriven EventType = "redriven"
	// EventStaleOutcome records a worker result that lost its fencing check (A1):
	// the lease had expired and another attempt owns the row. Meta["type"] holds
	// the event type the stale worker wanted to write.
	EventStaleOutcome EventType = "stale_outcome"
)

// Event is one entry in a delivery's timeline.
type Event struct {
	DeliveryID uuid.UUID
	Type       EventType
	Provider   string
	// Meta is free-form detail. It never contains an address (A12): use a masked
	// form or nothing.
	Meta map[string]any
	At   time.Time
}
