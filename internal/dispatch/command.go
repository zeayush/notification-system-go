package dispatch

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/template"
)

// Limits on a send request.
const (
	MaxIdempotencyKeyLen = 255
	// MaxDataBytes bounds the template data once encoded: it is stored with the
	// notification and loaded by every claim of every delivery.
	MaxDataBytes = 32 << 10
)

// hashVersion prefixes the canonical encoding. If the encoding ever changes,
// the new form gets a new version byte and, for as long as old keys can be
// retried, the service compares a stored hash against both forms. Without the
// prefix the two forms could not be told apart.
const hashVersion byte = 0x01

// SendCommand is a transactional send, as received.
type SendCommand struct {
	IdempotencyKey string
	TemplateKey    string
	// Channels nil means the template's default channels. Order is kept; it is
	// the order of the deliveries in the response.
	Channels []domain.Channel
	To       Recipient
	// Data is the template data, decoded with UseNumber so numbers keep the
	// exact text the client sent (amount_paise must not round-trip via float).
	Data      map[string]any
	Priority  domain.Priority
	SendAt    *time.Time
	ExpiresAt *time.Time
}

// Recipient is the inline recipient. Empty fields keep what is stored for the
// user (internal/store/postgres/users.go).
type Recipient struct {
	UserID string
	Name   string
	Email  string
	// Phone is as the client sent it. It is normalised by the service, and an
	// invalid one only skips SMS (PLAN §8 step 4): it is not a request error.
	Phone  string
	Locale string
}

// Validate checks everything that depends neither on the clock nor on stored
// state. Time-dependent rules (send_at too far ahead, expires_at passed) are
// checked by Service.Send after the idempotency lookup: a client retrying an
// OTP after it expired must get its original 202, not a 400.
func (c SendCommand) Validate() error {
	if err := validateIdempotencyKey(c.IdempotencyKey); err != nil {
		return err
	}
	if !template.ValidKey(c.TemplateKey) {
		return &domain.ValidationError{Field: "kind", Msg: template.KeyRule}
	}
	if err := validateChannels(c.Channels); err != nil {
		return err
	}
	if err := c.To.validate(); err != nil {
		return err
	}
	switch c.Priority {
	case domain.PriorityHigh, domain.PriorityBulk:
	default:
		return &domain.ValidationError{Field: "priority", Msg: "must be high or bulk"}
	}
	if err := validateData(c.Data); err != nil {
		return err
	}
	if c.SendAt != nil && c.ExpiresAt != nil && !c.ExpiresAt.After(*c.SendAt) {
		return &domain.ValidationError{Field: "expires_at", Msg: "must be after send_at"}
	}
	return nil
}

// The key goes into logs and an HTTP header, so it is restricted to visible
// ASCII. UUIDs, ULIDs and "booking-123:confirmed" all fit.
func validateIdempotencyKey(k string) error {
	if k == "" || len(k) > MaxIdempotencyKeyLen {
		return &domain.ValidationError{Field: "idempotency_key", Msg: fmt.Sprintf("required, at most %d characters", MaxIdempotencyKeyLen)}
	}
	for i := range len(k) {
		if k[i] < 0x21 || k[i] > 0x7e {
			return &domain.ValidationError{Field: "idempotency_key", Msg: "visible ASCII characters only"}
		}
	}
	return nil
}

func validateChannels(chs []domain.Channel) error {
	if chs == nil {
		return nil
	}
	if len(chs) == 0 {
		return &domain.ValidationError{Field: "channels", Msg: "must not be empty; omit it to use the template's defaults"}
	}
	seen := make(map[domain.Channel]bool, len(chs))
	for _, ch := range chs {
		if _, err := domain.ParseChannel(string(ch)); err != nil {
			return err // a *ValidationError; it truncates the client's string
		}
		if seen[ch] {
			return &domain.ValidationError{Field: "channels", Msg: fmt.Sprintf("%s listed twice", ch)}
		}
		seen[ch] = true
	}
	return nil
}

func (r Recipient) validate() error {
	if err := domain.ValidateUserID("to.user_id", r.UserID); err != nil {
		return err
	}
	if len(r.Name) > domain.MaxNameLen {
		return &domain.ValidationError{Field: "to.name", Msg: fmt.Sprintf("at most %d bytes", domain.MaxNameLen)}
	}
	if r.Email != "" && !domain.ValidEmail(r.Email) {
		return &domain.InvalidRecipientError{Field: "to.email", Msg: "not a valid email address"}
	}
	if r.Locale != "" && !domain.ValidLocale(r.Locale) {
		return &domain.ValidationError{Field: "to.locale", Msg: "must be a BCP 47 tag like en or en-IN"}
	}
	return nil
}

func validateData(data map[string]any) error {
	// A20: the renderer adds .user and .meta itself; data must not shadow them.
	for _, reserved := range []string{template.VarUser, template.VarMeta} {
		if _, ok := data[reserved]; ok {
			return &domain.ValidationError{Field: "data." + reserved, Msg: "reserved: the system sets it"}
		}
	}
	b, err := json.Marshal(data)
	if err != nil { // can't happen for decoded JSON; can for a caller-built map
		return &domain.ValidationError{Field: "data", Msg: "not encodable as JSON"}
	}
	if len(b) > MaxDataBytes {
		return &domain.ValidationError{Field: "data", Msg: fmt.Sprintf("at most %d bytes", MaxDataBytes)}
	}
	return nil
}

// canonical is the hashed form of a command. Field order is fixed by the
// struct; map keys are sorted by encoding/json. It holds only what the client
// sent, never a server default or the resolved template version: a change of
// default between a request and its retry must not turn into "key reused".
type canonical struct {
	IdempotencyKey string         `json:"k"`
	TemplateKey    string         `json:"t"`
	Channels       []string       `json:"c"`
	UserID         string         `json:"u"`
	Name           string         `json:"n"`
	Email          string         `json:"e"`
	Phone          string         `json:"p"`
	Locale         string         `json:"l"`
	Data           map[string]any `json:"d"`
	Priority       string         `json:"pr"`
	SendAt         string         `json:"s"`
	ExpiresAt      string         `json:"x"`
}

// Hash is sha256 over a version byte and the canonical JSON of c. Values are
// normalised first (email lower-cased, times in UTC), so requests that mean
// the same thing hash the same.
func (c SendCommand) Hash() [32]byte {
	can := canonical{
		IdempotencyKey: c.IdempotencyKey,
		TemplateKey:    c.TemplateKey,
		UserID:         c.To.UserID,
		Name:           c.To.Name,
		Email:          strings.ToLower(c.To.Email),
		Phone:          c.To.Phone,
		Locale:         c.To.Locale,
		Data:           c.Data,
		Priority:       string(c.Priority),
		SendAt:         canonicalTime(c.SendAt),
		ExpiresAt:      canonicalTime(c.ExpiresAt),
	}
	if can.Data == nil { // omitted and {} mean the same
		can.Data = map[string]any{}
	}
	if c.Channels != nil {
		can.Channels = make([]string, len(c.Channels))
		for i, ch := range c.Channels {
			can.Channels[i] = string(ch)
		}
	}
	b, err := json.Marshal(can)
	if err != nil {
		// Validate already encoded Data; reaching here is a programming error.
		panic(fmt.Sprintf("dispatch: hash: %v", err))
	}
	return sha256.Sum256(append([]byte{hashVersion}, b...))
}

func canonicalTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}
