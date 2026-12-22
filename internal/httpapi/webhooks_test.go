package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // Twilio's scheme
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/receipts"
)

type fakeProviderReceipts struct {
	mu     sync.Mutex
	dlrs   []receipts.ProviderReceipt
	twilio []string // "id status code"
	err    error
}

func (f *fakeProviderReceipts) ProviderReceipts(_ context.Context, _ string, rs []receipts.ProviderReceipt) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dlrs = append(f.dlrs, rs...)
	return f.err
}

func (f *fakeProviderReceipts) TwilioStatus(_ context.Context, id uuid.UUID, status, code string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.twilio = append(f.twilio, id.String()+" "+status+" "+code)
	return f.err
}

type fakeChaos struct {
	mu sync.Mutex
	m  map[string]provider.ChaosSettings
}

func (f *fakeChaos) SetChaos(_ context.Context, p string, s provider.ChaosSettings) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m[p] = s
	return nil
}

func (f *fakeChaos) AllChaos(_ context.Context, ps []string) (map[string]provider.ChaosSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]provider.ChaosSettings{}
	for _, p := range ps {
		out[p] = f.m[p]
	}
	return out, nil
}

const (
	testMSG91Secret = "s3cret-path"
	testTwilioToken = "twilio-token"
	testPublicURL   = "https://notify.example"
)

func webhookHarness(t *testing.T) (*harness, *fakeProviderReceipts, *fakeChaos) {
	t.Helper()
	h := newHarness(t)
	pr := &fakeProviderReceipts{}
	ch := &fakeChaos{m: map[string]provider.ChaosSettings{}}
	d := h.deps()
	d.Registry = nil // the harness's registry already holds this package's metrics
	d.Webhooks = Webhooks{Receipts: pr, MSG91Secret: testMSG91Secret, TwilioAuthToken: testTwilioToken, PublicURL: testPublicURL}
	d.Chaos, d.ChaosProviders = ch, []string{"msg91", "twilio", "fcm"}
	h.handler = New("127.0.0.1:0", d).Handler()
	return h, pr, ch
}

func TestMSG91Webhook(t *testing.T) {
	t.Parallel()
	h, pr, _ := webhookHarness(t)
	body := `[{"requestId":"req-1","report":[{"number":"919812345678","status":"1","desc":"DELIVERED"}]}]`

	if rec := h.do(t, http.MethodPost, "/webhooks/msg91/wrong", "", body); rec.Code != http.StatusNotFound {
		t.Fatalf("wrong secret: %d", rec.Code)
	}
	if rec := h.do(t, http.MethodPost, "/webhooks/msg91/"+testMSG91Secret, "", body); rec.Code != http.StatusOK {
		t.Fatalf("valid: %d %s", rec.Code, rec.Body)
	}
	if len(pr.dlrs) != 1 || pr.dlrs[0].MsgID != "req-1" {
		t.Fatalf("dlrs = %+v", pr.dlrs)
	}

	// The same report as a form field.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/msg91/"+testMSG91Secret,
		strings.NewReader(url.Values{"data": {body}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || len(pr.dlrs) != 2 {
		t.Fatalf("form: %d, %d dlrs", rec.Code, len(pr.dlrs))
	}

	if rec := h.do(t, http.MethodPost, "/webhooks/msg91/"+testMSG91Secret, "", `{"not":"a report"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("garbage: %d", rec.Code)
	}
	pr.err = errors.New("db down")
	if rec := h.do(t, http.MethodPost, "/webhooks/msg91/"+testMSG91Secret, "", body); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("store down: %d; want 503 so MSG91 retries", rec.Code)
	}
}

func twilioSignature(fullURL string, form url.Values) string {
	s := fullURL
	for _, k := range []string{"ErrorCode", "MessageSid", "MessageStatus"} { // sorted
		if v, ok := form[k]; ok {
			s += k + v[0]
		}
	}
	mac := hmac.New(sha1.New, []byte(testTwilioToken))
	mac.Write([]byte(s))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func postTwilio(t *testing.T, h *harness, path string, form url.Values, sig string) int {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Twilio-Signature", sig)
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec.Code
}

func TestTwilioWebhook(t *testing.T) {
	t.Parallel()
	h, pr, _ := webhookHarness(t)
	id := uuid.New()
	path := "/webhooks/twilio/status?d=" + id.String()
	form := url.Values{"MessageSid": {"SM1"}, "MessageStatus": {"undelivered"}, "ErrorCode": {"30003"}}
	// Signed over the public URL, not the internal host the request arrived on.
	sig := twilioSignature(testPublicURL+path, form)

	if code := postTwilio(t, h, path, form, sig); code != http.StatusOK {
		t.Fatalf("valid: %d", code)
	}
	if len(pr.twilio) != 1 || pr.twilio[0] != id.String()+" undelivered 30003" {
		t.Fatalf("calls = %v", pr.twilio)
	}

	tampered := url.Values{"MessageSid": {"SM1"}, "MessageStatus": {"delivered"}, "ErrorCode": {"30003"}}
	if code := postTwilio(t, h, path, tampered, sig); code != http.StatusForbidden {
		t.Errorf("tampered: %d", code)
	}
	if code := postTwilio(t, h, path, form, twilioSignature("http://127.0.0.1:8080"+path, form)); code != http.StatusForbidden {
		t.Errorf("signed over the internal URL: %d", code)
	}
	bad := "/webhooks/twilio/status?d=nope"
	if code := postTwilio(t, h, bad, form, twilioSignature(testPublicURL+bad, form)); code != http.StatusBadRequest {
		t.Errorf("bad delivery ID: %d", code)
	}
	if len(pr.twilio) != 1 {
		t.Errorf("%d calls after refused callbacks", len(pr.twilio))
	}
}

func TestWebhooks_OffWithoutSecrets(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if rec := h.do(t, http.MethodPost, "/webhooks/msg91/x", "", "[]"); rec.Code != http.StatusNotFound {
		t.Errorf("msg91: %d", rec.Code)
	}
	if rec := h.do(t, http.MethodPost, "/webhooks/twilio/status", "", ""); rec.Code != http.StatusNotFound {
		t.Errorf("twilio: %d", rec.Code)
	}
}

func TestChaosAdmin(t *testing.T) {
	t.Parallel()
	h, _, ch := webhookHarness(t)
	if rec := h.do(t, http.MethodPost, "/admin/chaos/msg91", h.sendKey, `{"error_rate":1}`); rec.Code != http.StatusForbidden {
		t.Fatalf("send key: %d", rec.Code)
	}
	rec := h.do(t, http.MethodPost, "/admin/chaos/msg91", h.adminKey, `{"error_rate":1,"latency_ms":250}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("set: %d %s", rec.Code, rec.Body)
	}
	if s := ch.m["msg91"]; s.ErrorRate != 1 || s.Latency != 250*time.Millisecond {
		t.Errorf("stored %+v", s)
	}

	rec = h.do(t, http.MethodGet, "/admin/chaos", h.adminKey, "")
	var all map[string]chaosBody
	if err := json.Unmarshal(rec.Body.Bytes(), &all); err != nil || all["msg91"].ErrorRate != 1 || all["msg91"].LatencyMS != 250 || len(all) != 3 {
		t.Errorf("list: %s (%v)", rec.Body, err)
	}

	for body, want := range map[string]int{
		`{"error_rate":1.5}`:    http.StatusBadRequest,
		`{"latency_ms":-1}`:     http.StatusBadRequest,
		`{"latency_ms":120000}`: http.StatusBadRequest,
		`{"errors":1}`:          http.StatusBadRequest,
	} {
		if rec := h.do(t, http.MethodPost, "/admin/chaos/msg91", h.adminKey, body); rec.Code != want {
			t.Errorf("%s: %d", body, rec.Code)
		}
	}
	if rec := h.do(t, http.MethodPost, "/admin/chaos/sns", h.adminKey, `{}`); rec.Code != http.StatusNotFound {
		t.Errorf("unknown provider: %d", rec.Code)
	}
}
