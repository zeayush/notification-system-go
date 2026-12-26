package client

import (
	"encoding/json"
	"time"
)

// These types are the SDK's own copy of the API's request and response
// bodies, not an import of the server's: the SDK has no dependency on the
// service's internals. The contract tests (test/e2e and the shared golden
// file in testdata) keep the two copies in step.

// Channels.
const (
	ChannelPush  = "push"
	ChannelEmail = "email"
	ChannelSMS   = "sms"
	// ChannelWhatsApp is accepted and recorded SKIPPED unsupported_channel,
	// so callers can request it before the service supports it.
	ChannelWhatsApp = "whatsapp"
)

// Priorities. Empty means the template category's default.
const (
	PriorityHigh = "high"
	PriorityBulk = "bulk"
)

// Delivery statuses, in lifecycle order; the last five are terminal.
const (
	StatusScheduled = "SCHEDULED"
	StatusPending   = "PENDING"
	StatusSending   = "SENDING"
	StatusRetry     = "RETRY"
	StatusSent      = "SENT"
	StatusDelivered = "DELIVERED"
	StatusOpened    = "OPENED"
	StatusClicked   = "CLICKED"
	StatusFailed    = "FAILED"
	StatusSkipped   = "SKIPPED"
	StatusExpired   = "EXPIRED"
	StatusCancelled = "CANCELLED"
)

// Broadcast statuses.
const (
	BroadcastStatusAccepted   = "ACCEPTED"
	BroadcastStatusFanningOut = "FANNING_OUT"
	BroadcastStatusDispatched = "DISPATCHED"
	BroadcastStatusCompleted  = "COMPLETED"
	BroadcastStatusCancelling = "CANCELLING"
	BroadcastStatusCancelled  = "CANCELLED"
)

// Notification is a send to one user: POST /v1/notifications.
type Notification struct {
	// IdempotencyKey identifies the business event. Retry with the same key.
	IdempotencyKey string `json:"idempotency_key"`
	// Kind is the template key, e.g. "booking_confirmed".
	Kind string `json:"kind"`
	// Channels to try; empty means the template's defaults.
	Channels []string       `json:"channels,omitempty"`
	To       Recipient      `json:"to"`
	Data     map[string]any `json:"data,omitempty"`
	Priority string         `json:"priority,omitempty"`
	// SendAt schedules the send; zero sends now.
	SendAt time.Time `json:"send_at,omitzero"`
	// ExpiresAt drops deliveries not sent by then (EXPIRED), e.g. an OTP.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

// Recipient is the user to notify. Name, Email and Phone are optional: where
// they are omitted the service uses the stored user's (PUT /v1/users/{id}).
type Recipient struct {
	UserID string `json:"user_id"`
	Name   string `json:"name,omitempty"`
	Email  string `json:"email,omitempty"`
	Phone  string `json:"phone,omitempty"` // E.164, or national for the service's default region
	Locale string `json:"locale,omitempty"`
}

// SendResponse is the answer to a send.
type SendResponse struct {
	ID         string     `json:"id"`
	Deliveries []Delivery `json:"deliveries"`
	// Replayed: this is the stored response to an earlier request with the
	// same idempotency key (HTTP 200, Idempotent-Replayed).
	Replayed bool `json:"-"`
	// Deferred: the service couldn't reach its queue when it accepted the
	// send (Notification-Queue: deferred). The send is stored and will go
	// out once the queue is back; nothing for the caller to do.
	Deferred bool `json:"-"`
}

// Delivery is one channel of a send, as accepted.
type Delivery struct {
	Channel string `json:"channel"`
	ID      string `json:"id"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"` // why it was SKIPPED
}

// NotificationDetail is a notification's timeline: GET /v1/notifications/{id}.
type NotificationDetail struct {
	ID              string           `json:"id"`
	Kind            string           `json:"kind"`
	TemplateVersion int              `json:"template_version"`
	Category        string           `json:"category"`
	Priority        string           `json:"priority"`
	Status          string           `json:"status"`
	Channels        []string         `json:"channels,omitempty"`
	SendAt          *time.Time       `json:"send_at,omitempty"`
	ExpiresAt       *time.Time       `json:"expires_at,omitempty"`
	CreatedAt       time.Time        `json:"created_at"`
	Deliveries      []DeliveryDetail `json:"deliveries"`
}

// DeliveryDetail is one delivery with its events.
type DeliveryDetail struct {
	ID            string     `json:"id"`
	UserID        string     `json:"user_id"`
	Channel       string     `json:"channel"`
	Status        string     `json:"status"`
	Reason        string     `json:"reason,omitempty"`
	Address       string     `json:"address,omitempty"` // masked
	Attempts      int        `json:"attempts"`
	MaxAttempts   int        `json:"max_attempts"`
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
	Provider      string     `json:"provider,omitempty"` // which provider sent it (failover shows here)
	LastError     string     `json:"last_error,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     *time.Time `json:"updated_at,omitempty"`
	Events        []Event    `json:"events,omitempty"`
}

// Event is one step in a delivery's life: "sent", "failover", "opened", ….
type Event struct {
	Type     string          `json:"type"`
	Provider string          `json:"provider,omitempty"`
	Meta     json.RawMessage `json:"meta,omitempty"`
	At       time.Time       `json:"at"`
}

// Broadcast is a send to an audience: POST /v1/broadcasts (admin scope).
type Broadcast struct {
	IdempotencyKey string         `json:"idempotency_key"`
	Kind           string         `json:"kind"`
	Channels       []string       `json:"channels,omitempty"`
	Audience       Audience       `json:"audience"`
	Data           map[string]any `json:"data,omitempty"`
	SendAt         time.Time      `json:"send_at,omitzero"`
}

// Audience selects who gets a broadcast: exactly one of All, Attrs or UserIDs. The audience is resolved
// when the broadcast is planned (at SendAt, or at once).
type Audience struct {
	All     bool              `json:"all,omitempty"`
	Attrs   map[string]string `json:"attrs,omitempty"`    // users whose attrs contain all of these
	UserIDs []string          `json:"user_ids,omitempty"` // at most 10,000
}

// BroadcastAccepted is the answer to creating or cancelling a broadcast.
type BroadcastAccepted struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Replayed bool   `json:"-"`
}

// BroadcastProgress is GET /v1/broadcasts/{id}.
type BroadcastProgress struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	ChunksTotal int    `json:"chunks_total"`
	ChunksDone  int    `json:"chunks_done"`
	// Deliveries counts the broadcast's deliveries by status.
	Deliveries map[string]int64 `json:"deliveries"`
	CreatedAt  time.Time        `json:"created_at"`
}

// User is the body of PUT /v1/users/{id}, which replaces the stored user.
type User struct {
	Name     string            `json:"name,omitempty"`
	Email    string            `json:"email,omitempty"`
	Phone    string            `json:"phone,omitempty"`
	Locale   string            `json:"locale,omitempty"`
	Timezone string            `json:"timezone,omitempty"` // IANA, e.g. Asia/Kolkata
	Attrs    map[string]string `json:"attrs,omitempty"`    // for broadcast audiences
}

// Device is a push token: POST /v1/users/{id}/devices.
type Device struct {
	Platform string `json:"platform"` // android, ios or web
	Token    string `json:"token"`
}

// errorBody is the API's error shape.
type errorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}
