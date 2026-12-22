package push

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/zeayush/notification-system-go/internal/config"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/provider"
)

// fakeFCM answers per token: a token's prefix picks the response.
//
//	ok-…      200 with a message name
//	dead-…    404 UNREGISTERED
//	busy-…    503 UNAVAILABLE, Retry-After 7
//	bad-…     400 INVALID_ARGUMENT about the payload
//	expired-… 401 without an FCM code (the access token expired)
type fakeFCM struct {
	mu       sync.Mutex
	requests []fcmRequest
	auth     []string
	paths    []string
}

func (f *fakeFCM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req fcmRequest
	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &req)
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.paths = append(f.paths, r.URL.Path)
	f.mu.Unlock()

	tok := req.Message.Token
	switch {
	case strings.HasPrefix(tok, "ok-"):
		_, _ = io.WriteString(w, `{"name":"projects/p/messages/`+tok+`"}`)
	case strings.HasPrefix(tok, "dead-"):
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, fcmBody(404, "NOT_FOUND", "UNREGISTERED", "Requested entity was not found."))
	case strings.HasPrefix(tok, "busy-"):
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, fcmBody(503, "UNAVAILABLE", "UNAVAILABLE", "try later"))
	case strings.HasPrefix(tok, "bad-"):
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, fcmBody(400, "INVALID_ARGUMENT", "INVALID_ARGUMENT", "Invalid value at 'message.data'"))
	case strings.HasPrefix(tok, "expired-"):
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":401,"status":"UNAUTHENTICATED","message":"invalid credentials"}}`)
	}
}

// seen returns what the fake received, under its lock: the race detector
// doesn't see the HTTP round trip as synchronisation.
func (f *fakeFCM) seen() (reqs []fcmRequest, auth, paths []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fcmRequest(nil), f.requests...), append([]string(nil), f.auth...), append([]string(nil), f.paths...)
}

func newTestFCM(t *testing.T) (*FCM, *fakeFCM) {
	t.Helper()
	fake := &fakeFCM{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	f, err := NewFCM(t.Context(), Config{Endpoint: srv.URL, ProjectID: "notify-test", Concurrency: 2}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	f.now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	return f, fake
}

func pushMsg(prio domain.Priority, devices ...domain.Device) provider.Message {
	id := uuid.NewString()
	return provider.Message{
		DeliveryID: id,
		Channel:    domain.ChannelPush,
		Priority:   prio,
		Push: &provider.PushContent{
			Devices: devices, Title: "Booking confirmed", Body: "Check-in Mon, 24 Jan",
			Link: "https://notify.example/t/c/x?s=1&u=y", TTL: 300 * time.Second,
			Data: map[string]string{"delivery_id": id, "rt": "receipt-token"},
		},
	}
}

func dev(p domain.Platform, token string) domain.Device {
	return domain.Device{ID: uuid.New(), Platform: p, Token: token}
}

func TestFCM_WebDeviceGetsADataOnlyMessage(t *testing.T) {
	t.Parallel()
	f, fake := newTestFCM(t)
	m := pushMsg(domain.PriorityHigh, dev(domain.PlatformWeb, "ok-web"))
	res, err := f.Send(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	if res.Provider != "fcm" || res.ProviderMsgID != "projects/p/messages/ok-web" || len(res.Devices) != 1 || res.Devices[0].Err != nil {
		t.Errorf("result %+v", res)
	}
	reqs, auth, paths := fake.seen()
	if paths[0] != "/v1/projects/notify-test/messages:send" || auth[0] != "Bearer sink" {
		t.Errorf("path %q auth %q", paths[0], auth[0])
	}
	got := reqs[0].Message
	want := fcmMessage{
		Token: "ok-web",
		Data: map[string]string{
			"delivery_id": m.DeliveryID, "rt": "receipt-token", "link": m.Push.Link,
			"title": "Booking confirmed", "body": "Check-in Mon, 24 Jan",
		},
		Webpush: &fcmWebpush{Headers: map[string]string{"Urgency": "high", "TTL": "300"}},
	}
	if a, b := mustJSON(t, got), mustJSON(t, want); a != b {
		t.Errorf("web message\n got %s\nwant %s", a, b)
	}
}

func TestFCM_NativeDevicesGetANotification(t *testing.T) {
	t.Parallel()
	f, fake := newTestFCM(t)
	m := pushMsg(domain.PriorityBulk, dev(domain.PlatformAndroid, "ok-android"), dev(domain.PlatformIOS, "ok-ios"))
	if _, err := f.Send(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	byToken := map[string]fcmMessage{}
	reqs, _, _ := fake.seen()
	for _, r := range reqs {
		byToken[r.Message.Token] = r.Message
	}
	a, i := byToken["ok-android"], byToken["ok-ios"]
	if a.Notification == nil || a.Notification.Title != "Booking confirmed" ||
		a.Android == nil || a.Android.Priority != "NORMAL" || a.Android.TTL != "300s" || a.Webpush != nil {
		t.Errorf("android message %s", mustJSON(t, a))
	}
	if i.Notification == nil || i.APNS == nil || i.APNS.Headers["apns-priority"] != "5" ||
		i.APNS.Headers["apns-expiration"] != "1800000300" {
		t.Errorf("ios message %s", mustJSON(t, i))
	}
	if _, ok := a.Data["title"]; ok {
		t.Error("native devices carry the title in the notification, not data")
	}
}

func TestFCM_OneAcceptedDeviceIsSent(t *testing.T) {
	t.Parallel()
	f, _ := newTestFCM(t)
	m := pushMsg(domain.PriorityHigh,
		dev(domain.PlatformWeb, "dead-1"), dev(domain.PlatformWeb, "ok-2"), dev(domain.PlatformWeb, "busy-3"))
	res, err := f.Send(t.Context(), m)
	if err != nil {
		t.Fatalf("%v; want SENT with one device accepted", err)
	}
	if res.ProviderMsgID != "projects/p/messages/ok-2" || len(res.Devices) != 3 {
		t.Fatalf("result %+v", res)
	}
	// The dead token is reported, so the policy disables it.
	if k, _ := provider.Classify(res.Devices[0].Err); res.Devices[0].Token != "dead-1" || k != provider.KindInvalidAddress {
		t.Errorf("device 0: %+v", res.Devices[0])
	}
}

func TestFCM_NoDeviceAccepted(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		tokens []string
		kind   provider.Kind
		code   string
		after  time.Duration
	}{
		{"all dead", []string{"dead-1", "dead-2"}, provider.KindInvalidAddress, "no_valid_device", 0},
		{"dead and busy", []string{"dead-1", "busy-2"}, provider.KindRetryable, "fcm_unavailable", 7 * time.Second},
		{"bad payload", []string{"bad-1", "dead-2"}, provider.KindPermanent, "fcm_invalid_argument", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, _ := newTestFCM(t)
			var devices []domain.Device
			for _, tok := range c.tokens {
				devices = append(devices, dev(domain.PlatformWeb, tok))
			}
			res, err := f.Send(t.Context(), pushMsg(domain.PriorityHigh, devices...))
			var pe *provider.Error
			if !errors.As(err, &pe) || pe.Kind != c.kind || pe.Code != c.code || pe.RetryAfter != c.after {
				t.Fatalf("%v; want %v %s after %v", err, c.kind, c.code, c.after)
			}
			// Device results come back with the error: dead tokens are still disabled.
			if len(res.Devices) != len(c.tokens) {
				t.Errorf("devices %+v", res.Devices)
			}
		})
	}
}

func TestFCM_401DropsTheCachedToken(t *testing.T) {
	t.Parallel()
	f, _ := newTestFCM(t)
	var made atomic.Int32
	f.newTokens = func() oauth2.TokenSource {
		made.Add(1)
		return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "t"})
	}
	_, err := f.Send(t.Context(), pushMsg(domain.PriorityHigh, dev(domain.PlatformWeb, "expired-1")))
	if k, _ := provider.Classify(err); k != provider.KindRetryable {
		t.Fatalf("%v; want retryable", err)
	}
	if made.Load() != 1 {
		t.Errorf("%d new token sources after a 401; want 1", made.Load())
	}
}

func TestFCM_RefusesWhatItCantSend(t *testing.T) {
	t.Parallel()
	f, fake := newTestFCM(t)
	for name, m := range map[string]provider.Message{
		"no push content": {DeliveryID: uuid.NewString(), Channel: domain.ChannelPush},
		"no devices":      pushMsg(domain.PriorityHigh),
	} {
		if _, err := f.Send(t.Context(), m); err == nil {
			t.Errorf("%s: sent", name)
		} else if k, _ := provider.Classify(err); k != provider.KindPermanent {
			t.Errorf("%s: %v; want permanent", name, err)
		}
	}
	if reqs, _, _ := fake.seen(); len(reqs) != 0 {
		t.Errorf("%d requests", len(reqs))
	}
}

func TestNewFCM_Validates(t *testing.T) {
	t.Parallel()
	if _, err := NewFCM(t.Context(), Config{Endpoint: config.FCMGoogleEndpoint, ProjectID: "p"}, http.DefaultClient); err == nil {
		t.Error("Google's endpoint without credentials accepted")
	}
	if _, err := NewFCM(t.Context(), Config{Endpoint: "http://localhost:8090"}, http.DefaultClient); err == nil {
		t.Error("no project ID accepted")
	}
	if _, err := NewFCM(t.Context(), Config{Endpoint: config.FCMGoogleEndpoint, Credentials: []byte(`{"type":"nonsense"}`)}, http.DefaultClient); err == nil {
		t.Error("malformed credentials accepted")
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
