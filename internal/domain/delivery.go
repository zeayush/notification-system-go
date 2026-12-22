package domain

import (
	"time"

	"github.com/google/uuid"
)

// Delivery is the unit of work: one notification, to one user, on one channel.
type Delivery struct {
	ID             uuid.UUID
	NotificationID uuid.UUID
	UserID         string
	Channel        Channel
	Priority       Priority
	Status         Status
	SkipReason     SkipReason
	// Address is the email or E.164 snapshot taken at plan time; empty for push,
	// which resolves devices at send time. Scrubbed when the user is deleted (A12).
	Address     string
	Attempts    int
	MaxAttempts int
	// NextAttemptAt is the not-before time for SCHEDULED, PENDING and RETRY (A2).
	NextAttemptAt time.Time
	LockedUntil   *time.Time
	EnqueuedAt    *time.Time
	CreatedAt     time.Time
}

// QueuedRef is what the repair sweeper needs to (re)create a delivery's queue
// entry: which stream, and from when.
type QueuedRef struct {
	ID       uuid.UUID
	Channel  Channel
	Priority Priority
	Status   Status
	// NotBefore is next_attempt_at (A2).
	NotBefore time.Time
	// Due is NotBefore <= the database's now(), computed in SQL (A11), so a
	// due row goes straight to its stream and a future one to the delayed set.
	Due bool
}

// ClaimedDelivery is everything a worker needs to send one delivery, loaded by a
// single claim query (internal/store/postgres/claim.go).
type ClaimedDelivery struct {
	// Delivery.Attempts is the value after the claim's increment: the fencing
	// token the outcome must carry (A1).
	Delivery
	TemplateKey     string
	TemplateVersion int
	Category        string
	// Mandatory means the category can't be unsubscribed from, so emails carry
	// no unsubscribe link.
	Mandatory bool
	Data      map[string]any
	ExpiresAt *time.Time
	// User is nil if the user was deleted after planning.
	User *User
	// Allowed is the current preference (or a mandatory category), evaluated at
	// claim time, so an unsubscribe during a broadcast takes effect immediately.
	Allowed    bool
	Suppressed bool
	Devices    []Device // push only
	StreamID   string   // set by the pool, not the store
}

// Outcome is the result of processing one claimed delivery.
type Outcome struct {
	DeliveryID uuid.UUID
	// Attempt is the fencing token: the outcome applies only if it still equals
	// deliveries.attempts (A1). Otherwise it is recorded as EventStaleOutcome.
	Attempt       int
	StreamID      string
	Next          Status // SENT | RETRY | FAILED | SKIPPED | EXPIRED
	SkipReason    SkipReason
	Provider      string
	ProviderMsgID string
	NextAttemptAt time.Time // RETRY only
	// LastError comes from provider messages, which can contain addresses. The
	// writer scrubs it (logging.Scrub) and truncates it to 1 KB before storing.
	LastError     string
	Events        []Event
	DisableTokens []string
	// Suppress adds (channel, address) to suppressions with reason 'invalid'.
	Suppress  bool
	CreatedAt time.Time // for the end-to-end latency metric
}
