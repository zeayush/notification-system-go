package fanout

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
)

func validCommand() BroadcastCommand {
	return BroadcastCommand{
		IdempotencyKey: "promo-2027-01",
		TemplateKey:    "weekend_offer",
		Audience:       domain.Audience{Attrs: map[string]string{"city": "BLR"}},
		Data:           map[string]any{"code": "WKND"},
	}
}

func TestBroadcastCommandValidate(t *testing.T) {
	t.Parallel()
	tooManyAttrs := map[string]string{}
	for i := range MaxAudienceAttrs + 1 {
		tooManyAttrs[strings.Repeat("a", i+1)] = "x"
	}
	tests := []struct {
		name   string
		mutate func(*BroadcastCommand)
		field  string // "" means valid
	}{
		{"valid", func(*BroadcastCommand) {}, ""},
		{"no key", func(c *BroadcastCommand) { c.IdempotencyKey = "" }, "idempotency_key"},
		{"bad kind", func(c *BroadcastCommand) { c.TemplateKey = "Bad Kind" }, "kind"},
		{"empty channels", func(c *BroadcastCommand) { c.Channels = []domain.Channel{} }, "channels"},
		{"no audience", func(c *BroadcastCommand) { c.Audience = domain.Audience{} }, "audience"},
		{"too many attrs", func(c *BroadcastCommand) { c.Audience = domain.Audience{Attrs: tooManyAttrs} }, "audience.attrs"},
		{"bad user id", func(c *BroadcastCommand) { c.Audience = domain.Audience{UserIDs: []string{""}} }, "audience.user_ids"},
		{"reserved data", func(c *BroadcastCommand) { c.Data = map[string]any{"user": "x"} }, "data.user"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := validCommand()
			tc.mutate(&c)
			err := c.Validate()
			if tc.field == "" {
				if err != nil {
					t.Fatalf("Validate = %v, want nil", err)
				}
				return
			}
			var ve *domain.ValidationError
			if !errors.As(err, &ve) || !strings.HasPrefix(ve.Field, tc.field) {
				t.Errorf("Validate = %v, want a ValidationError on %s", err, tc.field)
			}
		})
	}
}

func TestBroadcastCommandHash(t *testing.T) {
	t.Parallel()
	a := validCommand()
	a.Audience = domain.Audience{UserIDs: []string{"u1", "u2"}}
	b := a
	b.Audience = domain.Audience{UserIDs: []string{"u2", "u1"}}
	if a.Hash() != b.Hash() {
		t.Error("the same user IDs in another order hash differently; an audience is a set")
	}

	at := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	ist := at.In(time.FixedZone("IST", 5*3600+1800))
	c, d := a, a
	c.SendAt, d.SendAt = &at, &ist
	if c.Hash() != d.Hash() {
		t.Error("the same instant in two zones hashes differently")
	}

	e := a
	e.Data = map[string]any{"code": "OTHER"}
	if a.Hash() == e.Hash() {
		t.Error("different data, same hash")
	}
}
