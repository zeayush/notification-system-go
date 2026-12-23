package fanout

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/zeayush/notification-system-go/internal/dispatch"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/template"
)

// MaxAudienceAttrs bounds an attrs audience: each pair is one more containment
// test per user in the chunk query.
const MaxAudienceAttrs = 8

// BroadcastCommand is a broadcast, as received.
type BroadcastCommand struct {
	IdempotencyKey string
	TemplateKey    string
	Channels       []domain.Channel // nil: the template's defaults
	Audience       domain.Audience
	// Data is the same for every recipient. Per-user values come from .user
	// in the template, never from here.
	Data   map[string]any
	SendAt *time.Time
}

// Validate checks everything that depends neither on the clock nor on stored
// state, with the same rules as a transactional send where they overlap.
func (c BroadcastCommand) Validate() error {
	if err := dispatch.ValidateIdempotencyKey(c.IdempotencyKey); err != nil {
		return err
	}
	if !template.ValidKey(c.TemplateKey) {
		return &domain.ValidationError{Field: "kind", Msg: template.KeyRule}
	}
	if err := dispatch.ValidateChannels(c.Channels); err != nil {
		return err
	}
	if err := c.Audience.Validate(); err != nil {
		return err
	}
	if len(c.Audience.Attrs) > MaxAudienceAttrs {
		return &domain.ValidationError{Field: "audience.attrs", Msg: fmt.Sprintf("at most %d attributes", MaxAudienceAttrs)}
	}
	for k := range c.Audience.Attrs {
		if k == "" {
			return &domain.ValidationError{Field: "audience.attrs", Msg: "empty attribute name"}
		}
	}
	for _, id := range c.Audience.UserIDs {
		if err := domain.ValidateUserID("audience.user_ids", id); err != nil {
			return err
		}
	}
	return dispatch.ValidateData(c.Data)
}

// hashVersion and the "b" type marker: a broadcast and a transactional send
// with the same key never hash alike, so reusing a key across the two is
// ErrIdempotencyKeyReused, not a replay of the wrong thing.
const hashVersion byte = 0x01

type canonical struct {
	Type           string            `json:"type"`
	IdempotencyKey string            `json:"k"`
	TemplateKey    string            `json:"t"`
	Channels       []string          `json:"c"`
	All            bool              `json:"a"`
	Attrs          map[string]string `json:"at"`
	UserIDs        []string          `json:"u"`
	Data           map[string]any    `json:"d"`
	SendAt         string            `json:"s"`
}

// Hash is sha256 over a version byte and the canonical JSON of c. User IDs
// are sorted: an audience is a set, so the same IDs in another order are the
// same request.
func (c BroadcastCommand) Hash() [32]byte {
	can := canonical{
		Type:           "b",
		IdempotencyKey: c.IdempotencyKey,
		TemplateKey:    c.TemplateKey,
		All:            c.Audience.All,
		Attrs:          c.Audience.Attrs,
		Data:           c.Data,
	}
	if can.Data == nil {
		can.Data = map[string]any{}
	}
	if c.Channels != nil {
		can.Channels = make([]string, len(c.Channels))
		for i, ch := range c.Channels {
			can.Channels[i] = string(ch)
		}
	}
	if c.Audience.UserIDs != nil {
		can.UserIDs = slices.Sorted(slices.Values(c.Audience.UserIDs))
	}
	if c.SendAt != nil {
		can.SendAt = c.SendAt.UTC().Format(time.RFC3339Nano)
	}
	b, err := json.Marshal(can)
	if err != nil {
		panic(fmt.Sprintf("fanout: hash: %v", err)) // Validate already encoded Data
	}
	return sha256.Sum256(append([]byte{hashVersion}, b...))
}
