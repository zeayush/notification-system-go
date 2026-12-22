package dispatch

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
)

func validCommand() SendCommand {
	return SendCommand{
		IdempotencyKey: "0193f1c2-7c1e-7d4a-9b1a-3f0c2b9e1a11",
		TemplateKey:    "booking_confirmed",
		Channels:       []domain.Channel{domain.ChannelEmail, domain.ChannelWhatsApp},
		To:             Recipient{UserID: "guest_42", Name: "Asha", Email: "asha@example.com", Phone: "98123 45678"},
		Data:           map[string]any{"reservation_id": "R1", "amount_paise": json.Number("845000")},
		Priority:       domain.PriorityHigh,
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 24, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		edit      func(*SendCommand)
		field     string // "" = valid
		recipient bool   // want *InvalidRecipientError rather than *ValidationError
	}{
		{"valid", func(*SendCommand) {}, "", false},
		{"nil channels mean defaults", func(c *SendCommand) { c.Channels = nil }, "", false},
		{"phone is not validated here", func(c *SendCommand) { c.To.Phone = "not a phone" }, "", false},
		{"no key", func(c *SendCommand) { c.IdempotencyKey = "" }, "idempotency_key", false},
		{"long key", func(c *SendCommand) { c.IdempotencyKey = strings.Repeat("k", 256) }, "idempotency_key", false},
		{"key with space", func(c *SendCommand) { c.IdempotencyKey = "a b" }, "idempotency_key", false},
		{"key with non-ASCII", func(c *SendCommand) { c.IdempotencyKey = "clé" }, "idempotency_key", false},
		{"bad kind", func(c *SendCommand) { c.TemplateKey = "Booking-Confirmed" }, "kind", false},
		{"empty channels", func(c *SendCommand) { c.Channels = []domain.Channel{} }, "channels", false},
		{"unknown channel", func(c *SendCommand) { c.Channels = []domain.Channel{"fax"} }, "channel", false},
		{"duplicate channel", func(c *SendCommand) {
			c.Channels = []domain.Channel{domain.ChannelEmail, domain.ChannelEmail}
		}, "channels", false},
		{"bad user id", func(c *SendCommand) { c.To.UserID = "guest 42" }, "to.user_id", false},
		{"long name", func(c *SendCommand) { c.To.Name = strings.Repeat("n", 201) }, "to.name", false},
		{"bad email", func(c *SendCommand) { c.To.Email = "Asha <asha@example.com>" }, "to.email", true},
		{"bad locale", func(c *SendCommand) { c.To.Locale = "english" }, "to.locale", false},
		{"no priority", func(c *SendCommand) { c.Priority = "" }, "priority", false},
		{"reserved user", func(c *SendCommand) { c.Data["user"] = "x" }, "data.user", false},
		{"reserved meta", func(c *SendCommand) { c.Data["meta"] = "x" }, "data.meta", false},
		{"data too big", func(c *SendCommand) { c.Data["blob"] = strings.Repeat("x", MaxDataBytes) }, "data", false},
		{"expires before send", func(c *SendCommand) {
			c.SendAt, c.ExpiresAt = &at, ptr(at.Add(-time.Minute))
		}, "expires_at", false},
		{"expires at send", func(c *SendCommand) { c.SendAt, c.ExpiresAt = &at, &at }, "expires_at", false},
		{"expires after send", func(c *SendCommand) { c.SendAt, c.ExpiresAt = &at, ptr(at.Add(time.Minute)) }, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := validCommand()
			tc.edit(&c)
			err := c.Validate()
			var (
				ve  *domain.ValidationError
				ire *domain.InvalidRecipientError
			)
			switch {
			case tc.field == "":
				if err != nil {
					t.Fatalf("err = %v; want valid", err)
				}
			case tc.recipient:
				if !errors.As(err, &ire) || ire.Field != tc.field {
					t.Fatalf("err = %v; want InvalidRecipientError on %s", err, tc.field)
				}
			default:
				if !errors.As(err, &ve) || ve.Field != tc.field {
					t.Fatalf("err = %v; want ValidationError on %s", err, tc.field)
				}
			}
		})
	}
}

func TestHashStableAcrossMapOrder(t *testing.T) {
	t.Parallel()
	c := validCommand()
	for i := range 20 {
		c.Data[string(rune('a'+i))] = i
	}
	want := c.Hash()
	for range 100 {
		// A fresh map each time: Go randomises iteration order per map.
		d := make(map[string]any, len(c.Data))
		for k, v := range c.Data {
			d[k] = v
		}
		c2 := c
		c2.Data = d
		if c2.Hash() != want {
			t.Fatal("hash depends on map iteration order")
		}
	}
}

func TestHashIgnoresJSONKeyOrder(t *testing.T) {
	t.Parallel()
	decode := func(s string) map[string]any {
		dec := json.NewDecoder(strings.NewReader(s))
		dec.UseNumber()
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	a, b := validCommand(), validCommand()
	a.Data = decode(`{"x": 1, "nested": {"p": "q", "r": [1, 2]}}`)
	b.Data = decode(`{"nested": {"r": [1, 2], "p": "q"}, "x": 1}`)
	if a.Hash() != b.Hash() {
		t.Fatal("key order in the request body changed the hash")
	}
}

func TestHashNormalises(t *testing.T) {
	t.Parallel()
	base := validCommand()
	ist := time.FixedZone("IST", 5*3600+1800)
	at := time.Date(2027, 1, 24, 15, 30, 0, 0, ist)
	base.SendAt = &at

	same := base
	same.To.Email = "Asha@Example.COM"
	same.SendAt = ptr(at.UTC())
	if same.Hash() != base.Hash() {
		t.Error("email case or time zone changed the hash")
	}

	noData, emptyData := base, base
	noData.Data, emptyData.Data = nil, map[string]any{}
	if noData.Hash() != emptyData.Hash() {
		t.Error("omitted data and {} hash differently")
	}
}

func TestHashChangesWithContent(t *testing.T) {
	t.Parallel()
	base := validCommand().Hash()
	edits := map[string]func(*SendCommand){
		"data value":    func(c *SendCommand) { c.Data["reservation_id"] = "R2" },
		"channel order": func(c *SendCommand) { c.Channels = []domain.Channel{domain.ChannelWhatsApp, domain.ChannelEmail} },
		"defaults":      func(c *SendCommand) { c.Channels = nil },
		"priority":      func(c *SendCommand) { c.Priority = domain.PriorityBulk },
		"phone":         func(c *SendCommand) { c.To.Phone = "+919812345679" },
		"send_at":       func(c *SendCommand) { c.SendAt = ptr(time.Now()) },
	}
	for name, edit := range edits {
		c := validCommand()
		edit(&c)
		if c.Hash() == base {
			t.Errorf("%s: hash unchanged", name)
		}
	}
}

func ptr[T any](v T) *T { return &v }
