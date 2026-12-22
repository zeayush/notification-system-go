package domain

import (
	"net/mail"
	"regexp"
	"time"

	"github.com/google/uuid"
)

// Recipient field rules, shared by the users API and the send path so a user
// that can be created can also be sent to.
var (
	userIDRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
	localeRe = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)
)

// Recipient field limits.
const (
	MaxNameLen     = 200
	maxEmailLen    = 254
	maxLocaleBytes = 35
)

// ValidateUserID checks a caller-supplied user ID. IDs end up in logs, Redis
// keys and URLs, so they are kept to a safe alphabet.
func ValidateUserID(field, id string) error {
	if !userIDRe.MatchString(id) {
		return &ValidationError{Field: field, Msg: "user IDs are 1–128 characters of A-Z a-z 0-9 _ . : -"}
	}
	return nil
}

// ValidEmail reports whether s is a bare email address: no display name, no
// comments, at most 254 bytes.
func ValidEmail(s string) bool {
	if len(s) > maxEmailLen {
		return false
	}
	a, err := mail.ParseAddress(s)
	return err == nil && a.Name == "" && a.Address == s
}

// ValidLocale reports whether s looks like a BCP 47 tag (en, en-IN, zh-Hant-TW).
func ValidLocale(s string) bool {
	return len(s) <= maxLocaleBytes && localeRe.MatchString(s)
}

// RecipientState is everything the preference decision (internal/prefs) needs
// to know about one recipient, loaded in one query
// (internal/store/postgres/deliveries.go).
type RecipientState struct {
	Email string // lower-cased; "" if none
	Phone string // E.164; "" if none
	// PhoneInvalid means the request carried a phone that failed to normalise.
	// The send path sets it; the store doesn't know about the request.
	PhoneInvalid  bool
	ActiveDevices int
	// Enabled is the effective preference: the user's override, else the
	// category default. A channel without a default row is absent: disabled.
	Enabled map[Channel]bool
	// Suppressed means the channel's address is in suppressions.
	Suppressed map[Channel]bool
}

// IdempotencyRecord is what a stored notification says about the earlier
// request that used the same idempotency key.
type IdempotencyRecord struct {
	RequestHash [32]byte
	// Response is the stored 202 body, exactly as it was first returned (A8).
	Response []byte
}

// DeliveryView is a delivery with its event trail, for GET /v1/notifications/{id}.
type DeliveryView struct {
	Delivery
	Provider  string
	LastError string // scrubbed by the writer
	UpdatedAt time.Time
	Events    []Event
}

// DeliveryCursor is a position in a user's delivery history, newest first.
type DeliveryCursor struct {
	CreatedAt time.Time
	ID        uuid.UUID
}
