//go:build e2e

package e2e

import (
	"encoding/json"
	"html"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/zeayush/notification-system-go/pkg/client"
)

var (
	pixelRe = regexp.MustCompile(`https?://[^"'\s]+/t/o/[A-Za-z0-9_-]+\.gif`)
	clickRe = regexp.MustCompile(`href="(https?://[^"]+/t/c/[^"]+)"`)
)

// Send → open → click, through the tracking URLs in the email the provider
// received.
func TestEmailRoundTrip(t *testing.T) {
	user := newUser(t, "email", client.User{Name: "Asha", Email: "asha.track@example.com"})
	payLink := "https://hotel.example/pay/R-E2E?src=email"
	res, err := c.Send(t.Context(), client.Notification{
		IdempotencyKey: "e2e-email-" + runID,
		Kind:           "booking_held",
		Channels:       []string{client.ChannelEmail},
		To:             client.Recipient{UserID: user},
		Data: map[string]any{
			"reservation_id": "R-E2E", "check_in": "2027-01-24", "check_out": "2027-01-26", "amount_paise": 845000,
			"pay_link": payLink, "hold_expires_at": "2027-01-10T18:30:00Z", "hotel_name": "Seaview Residency",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	d := waitDelivery(t, res.ID, client.ChannelEmail, 30*time.Second, sentOrLater...)

	var msg struct {
		HTML string `json:"html"`
	}
	if err := json.Unmarshal(mustCall(t, http.StatusOK, http.MethodGet, sinkURL+"/smtp/messages/"+d.ID, nil), &msg); err != nil {
		t.Fatal(err)
	}
	pixel := pixelRe.FindString(msg.HTML)
	m := clickRe.FindStringSubmatch(msg.HTML)
	if pixel == "" || m == nil {
		t.Fatalf("no tracking pixel or link in the email:\n%s", msg.HTML)
	}
	click := html.UnescapeString(m[1])

	if status, h, _ := call(t, http.MethodGet, pixel, nil); status != http.StatusOK || h.Get("Content-Type") != "image/gif" {
		t.Fatalf("pixel: %d %s", status, h.Get("Content-Type"))
	}
	waitDelivery(t, res.ID, client.ChannelEmail, 10*time.Second, client.StatusOpened, client.StatusClicked)

	status, h, _ := call(t, http.MethodGet, click, nil)
	if status != http.StatusFound || h.Get("Location") != payLink {
		t.Fatalf("click: %d → %q, want 302 → %q", status, h.Get("Location"), payLink)
	}
	d = waitDelivery(t, res.ID, client.ChannelEmail, 10*time.Second, client.StatusClicked)
	for _, want := range []string{"sent", "opened", "clicked"} {
		if !slices.Contains(eventTypes(d), want) {
			t.Errorf("timeline events %v lack %q", eventTypes(d), want)
		}
	}
}

// SMS delivery reports: MSG91's DLR webhook, then Twilio's signed status
// callback after a failover. Both fakes live in the sink.
func TestSMSDeliveryReports(t *testing.T) {
	user := newUser(t, "sms", client.User{Name: "Ravi", Phone: "+919812300002"})
	send := func(t *testing.T, key string) string {
		t.Helper()
		res, err := c.Send(t.Context(), client.Notification{
			IdempotencyKey: key, Kind: "hold_expiring", Channels: []string{client.ChannelSMS},
			Priority: client.PriorityHigh, To: client.Recipient{UserID: user},
			Data: map[string]any{
				"reservation_id": "R-SMS", "pay_link": "https://hotel.example/pay/R-SMS",
				"hold_expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return res.ID
	}

	t.Run("msg91", func(t *testing.T) {
		id := send(t, "e2e-sms-msg91-"+runID)
		d := waitDelivery(t, id, client.ChannelSMS, 30*time.Second, client.StatusDelivered)
		if d.Provider != "msg91" {
			t.Fatalf("provider %q, want msg91", d.Provider)
		}
	})

	t.Run("twilio after failover", func(t *testing.T) {
		chaos(t, "msg91", map[string]any{"error_rate": 1})

		id := send(t, "e2e-sms-twilio-"+runID)
		d := waitDelivery(t, id, client.ChannelSMS, 30*time.Second, client.StatusDelivered)
		if d.Provider != "twilio" {
			t.Fatalf("provider %q, want twilio", d.Provider)
		}
		if !slices.Contains(eventTypes(d), "failover") {
			t.Errorf("timeline events %v lack failover", eventTypes(d))
		}
	})
}

// A small broadcast, to completion, and its replay.
func TestSmallBroadcast(t *testing.T) {
	const n = 10
	for i := range n {
		newUser(t, "bc"+strconv.Itoa(i), client.User{
			Email: "bc" + strconv.Itoa(i) + "." + runID + "@example.com",
			Attrs: map[string]string{"e2e_run": runID},
		})
	}
	b := client.Broadcast{
		IdempotencyKey: "e2e-bc-" + runID,
		Kind:           "waitlist_offer",
		Channels:       []string{client.ChannelEmail},
		Audience:       client.Audience{Attrs: map[string]string{"e2e_run": runID}},
		Data: map[string]any{
			"check_in": "2027-01-24", "check_out": "2027-01-26", "hotel_name": "Seaview Residency",
			"offer_link": "https://hotel.example/offer/E2E", "offer_expires_at": "2027-01-10T18:30:00Z",
		},
	}
	acc, err := c.CreateBroadcast(t.Context(), b)
	if err != nil {
		t.Fatal(err)
	}
	if acc.Status != client.BroadcastStatusAccepted || acc.Replayed {
		t.Fatalf("create = %+v", acc)
	}
	again, err := c.CreateBroadcast(t.Context(), b)
	if err != nil || !again.Replayed || again.ID != acc.ID {
		t.Fatalf("replay = %+v, %v; want the same ID, Replayed", again, err)
	}

	var p *client.BroadcastProgress
	eventually(t, 60*time.Second, "broadcast "+acc.ID, func() (bool, string) {
		p, err = c.BroadcastProgress(t.Context(), acc.ID)
		if err != nil {
			t.Fatal(err)
		}
		return p.Status == client.BroadcastStatusCompleted, p.Status
	})
	if p.Deliveries[client.StatusSent] != n || p.ChunksDone != p.ChunksTotal {
		t.Fatalf("progress = %+v, want %d SENT and every chunk done", p, n)
	}
}

// A permanent failure is a dead letter; redriven once the provider
// recovers, it is sent. Redriving a sent delivery is 409.
func TestRedriveFailedDelivery(t *testing.T) {
	user := newUser(t, "redrive", client.User{Email: "redrive." + runID + "@example.com"})
	knob(t, "smtp", map[string]any{"error_rate": 1, "error_status": 554})

	res, err := c.Send(t.Context(), client.Notification{
		IdempotencyKey: "e2e-redrive-" + runID,
		Kind:           "refund_processed",
		Channels:       []string{client.ChannelEmail},
		To:             client.Recipient{UserID: user},
		Data:           map[string]any{"reservation_id": "R-RD", "refund_amount_paise": 845000},
	})
	if err != nil {
		t.Fatal(err)
	}
	d := waitDelivery(t, res.ID, client.ChannelEmail, 30*time.Second, client.StatusFailed)

	mustCall(t, http.StatusOK, http.MethodPost, sinkURL+"/knobs/smtp", map[string]any{})
	mustCall(t, http.StatusAccepted, http.MethodPost, apiURL+"/admin/deliveries/"+d.ID+"/retry", nil)
	d = waitDelivery(t, res.ID, client.ChannelEmail, 30*time.Second, sentOrLater...)
	if !slices.Contains(eventTypes(d), "redriven") {
		t.Errorf("timeline events %v lack redriven", eventTypes(d))
	}
	mustCall(t, http.StatusConflict, http.MethodPost, apiURL+"/admin/deliveries/"+d.ID+"/retry", nil)
}
