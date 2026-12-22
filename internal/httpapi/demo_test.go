package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/tracking"
)

func TestPushReceipt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id := uuid.New()
	rt := h.signer.Token(tracking.PurposePushReceipt, id)

	rec := h.do(t, http.MethodPost, "/v1/receipts/push", "", `{"rt":"`+rt+`","event":"delivered"}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delivered: %d %s", rec.Code, rec.Body)
	}
	calls := h.receipts.recorded()
	if len(calls) != 1 || calls[0].kind != "push_delivered" || calls[0].id != id {
		t.Fatalf("calls = %+v", calls)
	}

	bad := map[string]string{
		"unknown event":  `{"rt":"` + rt + `","event":"clicked"}`,
		"open token":     `{"rt":"` + h.signer.Token(tracking.PurposeOpen, id) + `","event":"opened"}`,
		"tampered token": `{"rt":"` + flip(rt) + `","event":"opened"}`,
		"no token":       `{"event":"opened"}`,
		"unknown field":  `{"rt":"` + rt + `","event":"opened","delivery_id":"x"}`,
		"not json":       `rt=1`,
	}
	for name, body := range bad {
		if rec := h.do(t, http.MethodPost, "/v1/receipts/push", "", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if got := len(h.receipts.recorded()); got != 1 {
		t.Errorf("%d calls after bad requests; want 1", got)
	}
}

func TestPushReceipt_FailedRecordIs503(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.receipts.err = errors.New("db down")
	rt := h.signer.Token(tracking.PurposePushReceipt, uuid.New())
	rec := h.do(t, http.MethodPost, "/v1/receipts/push", "", `{"rt":"`+rt+`","event":"opened"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if n := trackingErrors(t, h.reg, "push"); n != 1 {
		t.Errorf("record errors = %v", n)
	}
}

func TestRegisterDevice_DemoKeyOnlyForDemoUsers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.users.users["guest_42"] = domain.User{ID: "guest_42"}
	h.users.users["demo_me"] = domain.User{ID: "demo_me"}
	body := `{"platform":"web","token":"tok"}`

	if rec := h.do(t, http.MethodPost, "/v1/users/demo_me/devices", h.demoKey, body); rec.Code != http.StatusOK {
		t.Fatalf("demo user: %d %s", rec.Code, rec.Body)
	}
	if rec := h.do(t, http.MethodPost, "/v1/users/guest_42/devices", h.demoKey, body); rec.Code != http.StatusForbidden {
		t.Fatalf("real user with the demo key: %d", rec.Code)
	}
	if rec := h.do(t, http.MethodPost, "/v1/users/guest_42/devices", h.sendKey, body); rec.Code != http.StatusOK {
		t.Fatalf("real user with a send key: %d", rec.Code)
	}
	// The demo key can do nothing else.
	for _, r := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/users/demo_me", ""},
		{http.MethodPut, "/v1/users/demo_x", `{}`},
		{http.MethodDelete, "/v1/users/demo_me/devices/tok", ""},
		{http.MethodPost, "/v1/notifications", `{}`},
	} {
		if rec := h.do(t, r.method, r.path, h.demoKey, r.body); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s: %d", r.method, r.path, rec.Code)
		}
	}
}

func testDemo(t *testing.T) *Demo {
	t.Helper()
	d, err := NewDemo(fstest.MapFS{
		"index.html": {Data: []byte("<!DOCTYPE html><title>demo</title>")},
		"app.js":     {Data: []byte("// app")},
		"sw.js":      {Data: []byte("// sw")},
	}, DemoConfig{
		Firebase:   FirebaseWebConfig{APIKey: "AIza", ProjectID: "p", MessagingSenderID: "1", AppID: "a"},
		VAPIDKey:   "BK</script>",
		APIKey:     "nsk_demo",
		UserPrefix: domain.DemoUserPrefix,
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDemo_ServesThePage(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	d := h.deps()
	d.Demo = testDemo(t)
	d.Registry = nil // the harness's registry already holds this package's metrics
	h.handler = New("127.0.0.1:0", d).Handler()

	for path, ctype := range map[string]string{
		"/demo/":          "text/html",
		"/demo/app.js":    "text/javascript",
		"/demo/sw.js":     "text/javascript",
		"/demo/config.js": "text/javascript",
	} {
		rec := h.do(t, http.MethodGet, path, "", "")
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), ctype) {
			t.Errorf("%s: %d %q", path, rec.Code, rec.Header().Get("Content-Type"))
		}
		if rec.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("%s: no CSP", path)
		}
	}
	cfg := h.do(t, http.MethodGet, "/demo/config.js", "", "").Body.String()
	if !strings.HasPrefix(cfg, "self.NOTIFY_DEMO = {") || !strings.Contains(cfg, `"userPrefix":"demo_"`) {
		t.Errorf("config.js = %s", cfg)
	}
	if strings.Contains(cfg, "</script>") {
		t.Error("config.js isn't escaped for embedding")
	}
	if rec := h.do(t, http.MethodGet, "/demo", "", ""); rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/demo/" {
		t.Errorf("/demo: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := h.do(t, http.MethodGet, "/demo/other", "", ""); rec.Code != http.StatusNotFound {
		t.Errorf("/demo/other: %d", rec.Code)
	}
}

func TestDemo_OffByDefault(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if rec := h.do(t, http.MethodGet, "/demo/", "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("%d", rec.Code)
	}
}

func TestNewDemo_MissingFile(t *testing.T) {
	t.Parallel()
	if _, err := NewDemo(fstest.MapFS{"index.html": {}}, DemoConfig{}); err == nil {
		t.Fatal("no error")
	}
}
