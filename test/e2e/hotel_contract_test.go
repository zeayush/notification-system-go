//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeayush/notification-system-go/pkg/client"
)

// hotelPayload is what the hotel sends for one of its ten kinds (PLAN §16).
// The files in testdata/hotel are the hotel's payloads; keep them in step
// with the hotel repo, so a change on either side shows up as a diff here.
type hotelPayload struct {
	Kind     string         `json:"kind"`
	Channels []string       `json:"channels"`
	Data     map[string]any `json:"data"`
}

// TestHotelContract is the guard for PLAN §16's "maps onto this field for
// field": every kind the hotel sends renders on every channel with the
// hotel's data, is accepted with the hotel's channels, and reaches the
// providers. whatsapp is recorded SKIPPED unsupported_channel.
func TestHotelContract(t *testing.T) {
	files, err := filepath.Glob("testdata/hotel/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 10 {
		t.Fatalf("%d hotel payloads in testdata/hotel, want the hotel's 10 kinds", len(files))
	}
	user := newUser(t, "hotel", client.User{Name: "Asha", Email: "asha.e2e@example.com", Phone: "+919812345678"})
	if err := c.RegisterDevice(t.Context(), user, client.Device{Platform: "android", Token: "e2e-hotel-" + runID}); err != nil {
		t.Fatal(err)
	}

	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var p hotelPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if want := strings.TrimSuffix(filepath.Base(f), ".json"); p.Kind != want {
			t.Fatalf("%s: kind %q, want %q", f, p.Kind, want)
		}

		t.Run(p.Kind, func(t *testing.T) {
			// The template's required vars are exactly covered by the
			// hotel's data: every channel previews without an error.
			var preview struct {
				Channels []struct {
					Channel string  `json:"channel"`
					Error   *string `json:"error"`
				} `json:"channels"`
			}
			b := mustCall(t, http.StatusOK, http.MethodPost, apiURL+"/v1/templates/"+p.Kind+"/preview",
				map[string]any{"data": p.Data})
			if err := json.Unmarshal(b, &preview); err != nil {
				t.Fatal(err)
			}
			if len(preview.Channels) == 0 {
				t.Fatalf("preview has no channels: %s", b)
			}
			for _, ch := range preview.Channels {
				if ch.Error != nil {
					t.Errorf("%s doesn't render with the hotel's data: %s", ch.Channel, *ch.Error)
				}
			}

			res, err := c.Send(t.Context(), client.Notification{
				IdempotencyKey: "e2e-hotel-" + runID + "-" + p.Kind,
				Kind:           p.Kind,
				Channels:       p.Channels,
				To:             client.Recipient{UserID: user},
				Data:           p.Data,
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Deliveries) != len(p.Channels) {
				t.Fatalf("%d deliveries for channels %v", len(res.Deliveries), p.Channels)
			}
			for _, d := range res.Deliveries {
				if d.Channel == client.ChannelWhatsApp {
					if d.Status != client.StatusSkipped || d.Reason != "unsupported_channel" {
						t.Errorf("whatsapp = %s %s, want SKIPPED unsupported_channel", d.Status, d.Reason)
					}
					continue
				}
				waitDelivery(t, res.ID, d.Channel, 30*time.Second, sentOrLater...)
			}
		})
	}
}
