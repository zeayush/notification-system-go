package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite testdata/send_request.golden.json")

// fullNotification sets every field. Its encoding is the golden file, which
// the server's DTO test decodes too (internal/httpapi): a change on either
// side shows up as a failing test.
func fullNotification() Notification {
	return Notification{
		IdempotencyKey: "booking-R-8F3K2Q-confirmed",
		Kind:           "booking_confirmed",
		Channels:       []string{ChannelEmail, ChannelSMS},
		To:             Recipient{UserID: "guest_42", Name: "Asha", Email: "asha@example.com", Phone: "+919812345678", Locale: "en"},
		Data:           map[string]any{"reservation_id": "R-8F3K2Q", "check_in": "2027-01-24", "amount_paise": 845000},
		Priority:       PriorityHigh,
		SendAt:         time.Date(2027, 1, 23, 9, 0, 0, 0, time.UTC),
		ExpiresAt:      time.Date(2027, 1, 23, 10, 0, 0, 0, time.UTC),
	}
}

// server answers every request with handler and records the last request
// and its body.
type server struct {
	*httptest.Server
	req  *http.Request
	body []byte
}

func newServer(t *testing.T, handler http.HandlerFunc) (*server, *Client) {
	t.Helper()
	s := &server{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.req = r
		s.body, _ = io.ReadAll(r.Body)
		handler(w, r)
	}))
	t.Cleanup(s.Close)
	c, err := New(s.URL, "nsk_test", WithUserAgent("hotel-backend/test"))
	if err != nil {
		t.Fatal(err)
	}
	return s, c
}

func reply(status int, body string, headers ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i+1 < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

const accepted = `{"id":"0190f5d2-7c1e-7b3a-9c51-2f0e5a1b6c7d","deliveries":[
  {"channel":"email","id":"0190f5d2-7c1e-7b3a-9c51-2f0e5a1b6c7e","status":"PENDING"},
  {"channel":"sms","id":"0190f5d2-7c1e-7b3a-9c51-2f0e5a1b6c7f","status":"SKIPPED","reason":"no_address"}]}`

func TestSend(t *testing.T) {
	t.Parallel()
	s, c := newServer(t, reply(http.StatusAccepted, accepted))

	res, err := c.Send(t.Context(), fullNotification())
	if err != nil {
		t.Fatal(err)
	}
	if res.ID != "0190f5d2-7c1e-7b3a-9c51-2f0e5a1b6c7d" || len(res.Deliveries) != 2 || res.Replayed || res.Deferred {
		t.Fatalf("response = %+v", res)
	}
	if d := res.Deliveries[1]; d.Status != StatusSkipped || d.Reason != "no_address" {
		t.Fatalf("delivery = %+v", d)
	}
	if s.req.Method != http.MethodPost || s.req.URL.Path != "/v1/notifications" {
		t.Fatalf("request %s %s", s.req.Method, s.req.URL.Path)
	}
	for h, want := range map[string]string{
		"Authorization": "Bearer nsk_test", "Content-Type": "application/json", "User-Agent": "hotel-backend/test",
	} {
		if got := s.req.Header.Get(h); got != want {
			t.Errorf("%s = %q, want %q", h, got, want)
		}
	}
}

func TestSendBodyMatchesGolden(t *testing.T) {
	t.Parallel()
	s, c := newServer(t, reply(http.StatusAccepted, accepted))
	if _, err := c.Send(t.Context(), fullNotification()); err != nil {
		t.Fatal(err)
	}
	const golden = "testdata/send_request.golden.json"
	if *update {
		if err := os.WriteFile(golden, append(s.body, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(s.body, bytes.TrimSpace(want)) {
		t.Fatalf("request body differs from %s (go test -update to accept):\ngot  %s\nwant %s", golden, s.body, want)
	}
}

func TestZeroTimesAndEmptyFieldsAreOmitted(t *testing.T) {
	t.Parallel()
	s, c := newServer(t, reply(http.StatusAccepted, accepted))
	if _, err := c.Send(t.Context(), Notification{IdempotencyKey: "k", Kind: "otp", To: Recipient{UserID: "u"}}); err != nil {
		t.Fatal(err)
	}
	if got, want := string(s.body), `{"idempotency_key":"k","kind":"otp","to":{"user_id":"u"}}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

func TestReplayAndDeferredHeaders(t *testing.T) {
	t.Parallel()
	_, c := newServer(t, reply(http.StatusOK, accepted, "Idempotent-Replayed", "true", "Notification-Queue", "deferred"))
	res, err := c.Send(t.Context(), fullNotification())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Replayed || !res.Deferred {
		t.Fatalf("Replayed %v Deferred %v, want both", res.Replayed, res.Deferred)
	}
}

func TestErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		status     int
		body       string
		headers    []string
		permanent  bool
		code       string
		retryAfter time.Duration
	}{
		{
			"422 template data", 422, `{"code":"template_data_invalid","message":"check_in is required","request_id":"r1"}`,
			nil, true, "template_data_invalid", 0,
		},
		{
			"409 window expired", 409, `{"code":"idempotency_window_expired","message":"too old"}`,
			nil, true, "idempotency_window_expired", 0,
		},
		{"401", 401, `{"code":"unauthorized","message":"bad key"}`, nil, true, "unauthorized", 0},
		{
			"429 retry after", 429, `{"code":"rate_limited","message":"slow down"}`,
			[]string{"Retry-After", "7"},
			false, "rate_limited", 7 * time.Second,
		},
		{"503", 503, `{"code":"unavailable","message":"retry"}`, []string{"Retry-After", "1"}, false, "unavailable", time.Second},
		{"502 from a proxy, not JSON", 502, `<html>Bad Gateway</html>`, nil, false, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, c := newServer(t, reply(tc.status, tc.body, tc.headers...))
			_, err := c.Send(t.Context(), fullNotification())
			var ae *APIError
			if !errors.As(err, &ae) {
				t.Fatalf("err = %v (%T), want *APIError", err, err)
			}
			if ae.Status != tc.status || ae.Code != tc.code || ae.RetryAfter != tc.retryAfter {
				t.Fatalf("APIError = %+v", ae)
			}
			if got := errors.Is(err, ErrPermanent); got != tc.permanent {
				t.Fatalf("errors.Is(err, ErrPermanent) = %v, want %v", got, tc.permanent)
			}
			if ae.Message == "" || !strings.Contains(err.Error(), ae.Message) {
				t.Fatalf("Error() = %q, Message %q", err.Error(), ae.Message)
			}
		})
	}
}

func TestRequestIDFromBody(t *testing.T) {
	t.Parallel()
	_, c := newServer(t, reply(400, `{"code":"invalid_request","message":"x","request_id":"req-9"}`, "X-Request-ID", "hdr-1"))
	_, err := c.Send(t.Context(), fullNotification())
	var ae *APIError
	if !errors.As(err, &ae) || ae.RequestID != "req-9" {
		t.Fatalf("err = %v", err)
	}
}

func TestTransportErrorIsNotAPIError(t *testing.T) {
	t.Parallel()
	s, c := newServer(t, reply(http.StatusAccepted, accepted))
	s.Close() // connection refused from now on
	_, err := c.Send(t.Context(), fullNotification())
	var ae *APIError
	if err == nil || errors.As(err, &ae) || errors.Is(err, ErrPermanent) {
		t.Fatalf("err = %v, want a retryable transport error", err)
	}
}

func TestContextCancellation(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	_, c := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.WriteHeader(http.StatusAccepted)
	})
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err := c.Send(ctx, fullNotification())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestBroadcastCalls(t *testing.T) {
	t.Parallel()
	s, c := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/broadcasts":
			reply(http.StatusAccepted, `{"id":"b1","status":"ACCEPTED"}`)(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/broadcasts/b1":
			reply(http.StatusOK, `{"id":"b1","status":"FANNING_OUT","chunks_total":10,"chunks_done":4,
				"deliveries":{"PENDING":3000,"SENT":1000},"created_at":"2027-01-23T09:00:00Z"}`)(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/broadcasts/b1/cancel":
			reply(http.StatusAccepted, `{"id":"b1","status":"CANCELLING"}`)(w, r)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := t.Context()
	acc, err := c.CreateBroadcast(ctx, Broadcast{
		IdempotencyKey: "offer-w4", Kind: "weekend_offer", Audience: Audience{Attrs: map[string]string{"city": "BLR"}},
	})
	if err != nil || acc.ID != "b1" || acc.Status != BroadcastStatusAccepted {
		t.Fatalf("create = %+v, %v", acc, err)
	}
	var sent map[string]any
	if err := json.Unmarshal(s.body, &sent); err != nil {
		t.Fatal(err)
	}
	if _, ok := sent["send_at"]; ok {
		t.Fatalf("zero SendAt was sent: %s", s.body)
	}
	p, err := c.BroadcastProgress(ctx, "b1")
	if err != nil || p.ChunksDone != 4 || p.Deliveries[StatusSent] != 1000 {
		t.Fatalf("progress = %+v, %v", p, err)
	}
	if err := c.CancelBroadcast(ctx, "b1"); err != nil {
		t.Fatal(err)
	}
}

func TestNew(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"", "localhost:8080", "ftp://x", "http://"} {
		if _, err := New(base, "k"); err == nil {
			t.Errorf("New(%q) accepted", base)
		}
	}
	if _, err := New("http://localhost:8080", ""); err == nil {
		t.Error("empty key accepted")
	}
	c, err := New("http://localhost:8080/", "k", WithTimeout(3*time.Second))
	if err != nil || c.hc.Timeout != 3*time.Second || c.base.String() != "http://localhost:8080" {
		t.Fatalf("New = %+v, %v", c, err)
	}
	hc := &http.Client{}
	c, _ = New("http://localhost:8080", "k", WithHTTPClient(hc), WithTimeout(time.Second))
	if c.hc != hc || hc.Timeout != 0 {
		t.Fatal("WithHTTPClient's client was replaced or modified")
	}
}

func TestRetryAfterDate(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 23, 9, 0, 0, 0, time.UTC)
	if d := retryAfter(now.Add(90*time.Second).Format(http.TimeFormat), now); d != 90*time.Second {
		t.Fatalf("retryAfter(date) = %v, want 90s", d)
	}
	if d := retryAfter("soon", now); d != 0 {
		t.Fatalf("retryAfter(garbage) = %v", d)
	}
}
