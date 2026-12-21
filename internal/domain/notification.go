package domain

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// NotificationType distinguishes one-recipient sends from broadcasts.
type NotificationType string

// Notification types.
const (
	NotificationTransactional NotificationType = "transactional"
	NotificationBroadcast     NotificationType = "broadcast"
)

// Notification is one accepted request: a transactional send or a broadcast.
type Notification struct {
	ID              uuid.UUID
	ClientID        uuid.UUID
	Type            NotificationType
	IdempotencyKey  string
	RequestHash     [32]byte
	TemplateKey     string
	TemplateVersion int // pinned at accept time
	Category        string
	Priority        Priority
	Channels        []Channel // nil = the template's default channels
	Data            map[string]any
	Audience        *Audience // broadcasts only
	Status          NotificationStatus
	SendAt          *time.Time
	ExpiresAt       *time.Time
	CreatedAt       time.Time
}

// MaxAudienceUserIDs bounds an explicit broadcast audience. Larger audiences are
// expressed with attributes.
const MaxAudienceUserIDs = 10_000

// Audience selects the recipients of a broadcast. Exactly one field is set.
type Audience struct {
	All     bool
	Attrs   map[string]string
	UserIDs []string
}

// Validate checks that exactly one selector is set and that an explicit list is
// non-empty and at most MaxAudienceUserIDs long.
func (a Audience) Validate() error {
	set := 0
	if a.All {
		set++
	}
	if len(a.Attrs) > 0 {
		set++
	}
	if a.UserIDs != nil {
		set++
	}
	switch {
	case set != 1:
		return &ValidationError{Field: "audience", Msg: "exactly one of all, attrs or user_ids must be set"}
	case a.UserIDs != nil && len(a.UserIDs) == 0:
		return &ValidationError{Field: "audience.user_ids", Msg: "must not be empty"}
	case len(a.UserIDs) > MaxAudienceUserIDs:
		return &ValidationError{
			Field: "audience.user_ids",
			Msg:   fmt.Sprintf("at most %d user IDs; use attrs for larger audiences", MaxAudienceUserIDs),
		}
	}
	return nil
}
