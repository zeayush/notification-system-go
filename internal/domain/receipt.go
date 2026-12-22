package domain

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Advance is what a receipt did to its delivery's status (PLAN §14, A22).
type Advance int

// Advances.
const (
	// Moved: the status changed.
	Moved Advance = iota
	// NotAhead: the delivery is already at or past the receipt's rank, or is
	// FAILED/SKIPPED/EXPIRED/CANCELLED. The event is stored; the status isn't touched.
	NotAhead
	// NotYetSent: a worker still owns the row (PENDING, SENDING, RETRY,
	// SCHEDULED). The event is stored, and the receipt parked for the
	// reconciler, because the worker's outcome would overwrite it (A22).
	NotYetSent
	// NotFound: no such delivery.
	NotFound
)

// String implements fmt.Stringer.
func (a Advance) String() string {
	switch a {
	case Moved:
		return "moved"
	case NotAhead:
		return "not_ahead"
	case NotYetSent:
		return "not_yet_sent"
	case NotFound:
		return "not_found"
	}
	return "unknown"
}

// PendingReceipt is a receipt parked until the worker's outcome lands (A22):
// by delivery ID (opens, clicks, push receipts) or by provider message ID
// (SMS delivery reports that arrive before the ID was stored).
type PendingReceipt struct {
	Provider      string
	DeliveryID    uuid.UUID // zero: match by ProviderMsgID
	ProviderMsgID string
	To            Status
	Event         Event
	// EventRecorded: Event is already in the delivery's timeline (it was
	// found, but still owned by a worker). Otherwise the reconciler records
	// it when it finds the delivery.
	EventRecorded bool
	Payload       json.RawMessage
	ReceivedAt    time.Time
}

// ReconcileStats is what one reconciler batch did.
type ReconcileStats struct {
	Seen    int            // parked receipts examined
	Applied int            // matched and applied (moved or already ahead): deleted
	Dropped map[string]int // unmatched past the max age, by provider: deleted
}
