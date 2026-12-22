package httpapi

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/receipts"
	"github.com/zeayush/notification-system-go/internal/tracking"
)

type receiptCall struct {
	kind   string
	id     uuid.UUID
	target string
	meta   receipts.Meta
}

// fakeReceipts records calls and returns err.
type fakeReceipts struct {
	mu    sync.Mutex
	calls []receiptCall
	err   error
}

func (f *fakeReceipts) add(c receiptCall) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
	return f.err
}

func (f *fakeReceipts) Opened(_ context.Context, id uuid.UUID, m receipts.Meta) error {
	return f.add(receiptCall{kind: "open", id: id, meta: m})
}

func (f *fakeReceipts) Clicked(_ context.Context, id uuid.UUID, target string, m receipts.Meta) error {
	return f.add(receiptCall{kind: "click", id: id, target: target, meta: m})
}

func (f *fakeReceipts) Unsubscribed(_ context.Context, id uuid.UUID, m receipts.Meta) error {
	return f.add(receiptCall{kind: "unsubscribe", id: id, meta: m})
}

// PushReceipt refuses an unknown event as receipts.Service does.
func (f *fakeReceipts) PushReceipt(_ context.Context, id uuid.UUID, event string, m receipts.Meta) error {
	if event != receipts.PushDelivered && event != receipts.PushOpened {
		return &domain.ValidationError{Field: "event", Msg: "unknown"}
	}
	return f.add(receiptCall{kind: "push_" + event, id: id, meta: m})
}

func (f *fakeReceipts) recorded() []receiptCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]receiptCall(nil), f.calls...)
}

func testSigner(t *testing.T) *tracking.Signer {
	t.Helper()
	s, err := tracking.NewSigner(map[byte][]byte{1: bytes.Repeat([]byte{7}, tracking.KeySize)}, 1)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func clickPath(s *tracking.Signer, id uuid.UUID, target, sig string) string {
	return "/t/c/" + s.Token(tracking.PurposeClick, id) + "?" + url.Values{"u": {target}, "s": {sig}}.Encode()
}

// trackingErrors reads notif_tracking_record_errors_total{kind} from reg.
func trackingErrors(t *testing.T, reg *prometheus.Registry, kind string) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "notif_tracking_record_errors_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "kind" && l.GetValue() == kind {
					return m.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

func assertGIF(t *testing.T, name string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/gif" ||
		!strings.Contains(rec.Header().Get("Cache-Control"), "no-store") || !bytes.Equal(rec.Body.Bytes(), tracking.GIF) {
		t.Errorf("%s: %d %v, %d bytes; want the GIF", name, rec.Code, rec.Header(), rec.Body.Len())
	}
}

func TestOpenPixel_RecordsAValidOpen(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id := uuid.New()
	req := newReq(t, http.MethodGet, "/t/o/"+h.signer.Token(tracking.PurposeOpen, id)+".gif")
	req.Header.Set("User-Agent", "Mail/1.0")
	assertGIF(t, "valid", serve(h, req))

	calls := h.receipts.recorded()
	if len(calls) != 1 || calls[0].kind != "open" || calls[0].id != id {
		t.Fatalf("calls = %+v", calls)
	}
	// httptest's RemoteAddr is 192.0.2.1:1234: the port is dropped here, the
	// address is truncated by receipts.
	if m := calls[0].meta; m.UserAgent != "Mail/1.0" || m.IP != "192.0.2.1" {
		t.Errorf("meta = %+v", m)
	}
}

func TestOpenPixel_AlwaysServesTheGIF(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id := uuid.New()
	good := h.signer.Token(tracking.PurposeOpen, id)
	for name, path := range map[string]string{
		"garbage":       "/t/o/garbage.gif",
		"no suffix":     "/t/o/" + good,
		"click purpose": "/t/o/" + h.signer.Token(tracking.PurposeClick, id) + ".gif",
		"flipped":       "/t/o/" + flip(good) + ".gif",
	} {
		assertGIF(t, name, h.do(t, http.MethodGet, path, "", ""))
	}
	if n := len(h.receipts.recorded()); n != 0 {
		t.Errorf("recorded %d opens", n)
	}
}

func TestOpenPixel_StoreErrorStillServesTheGIF(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.receipts.err = errors.New("db down")
	assertGIF(t, "store down", h.do(t, http.MethodGet, "/t/o/"+h.signer.Token(tracking.PurposeOpen, uuid.New())+".gif", "", ""))
	if got := trackingErrors(t, h.reg, "open"); got != 1 {
		t.Errorf("tracking errors = %v; want 1", got)
	}
}

func TestClick_RedirectsAndRecords(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id := uuid.New()
	target := "https://hotel.example/booking/42?ref=email&x=a%20b"
	rec := h.do(t, http.MethodGet, clickPath(h.signer, id, target, h.signer.LinkSig(id, target)), "", "")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != target {
		t.Fatalf("%d Location %q; want 302 %q", rec.Code, rec.Header().Get("Location"), target)
	}
	calls := h.receipts.recorded()
	if len(calls) != 1 || calls[0].kind != "click" || calls[0].id != id || calls[0].target != target {
		t.Errorf("calls = %+v", calls)
	}
}

func TestClick_RecordFailureStillRedirects(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.receipts.err = errors.New("db down")
	id := uuid.New()
	target := "https://hotel.example/"
	rec := h.do(t, http.MethodGet, clickPath(h.signer, id, target, h.signer.LinkSig(id, target)), "", "")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != target {
		t.Errorf("%d %q", rec.Code, rec.Header().Get("Location"))
	}
	if got := trackingErrors(t, h.reg, "click"); got != 1 {
		t.Errorf("tracking errors = %v; want 1", got)
	}
}

func TestClick_RejectsWithoutRedirecting(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id := uuid.New()
	target := "https://hotel.example/booking/42"
	sig := h.signer.LinkSig(id, target)
	signed := func(u string) string { return clickPath(h.signer, id, u, h.signer.LinkSig(id, u)) }
	cases := map[string]string{
		"tampered target": clickPath(h.signer, id, "https://evil.example/", sig),
		"tampered sig":    clickPath(h.signer, id, target, flip(sig)),
		"other delivery":  clickPath(h.signer, uuid.New(), target, sig),
		"open token":      "/t/c/" + h.signer.Token(tracking.PurposeOpen, id) + "?" + url.Values{"u": {target}, "s": {sig}}.Encode(),
		"no sig":          "/t/c/" + h.signer.Token(tracking.PurposeClick, id) + "?u=" + url.QueryEscape(target),
		// Signed by us, but not somewhere a click may go.
		"javascript": signed("javascript:alert(1)"),
		"data":       signed("data:text/html,hi"),
		"relative":   signed("/admin"),
		"no host":    signed("https:///x"),
	}
	for name, path := range cases {
		rec := h.do(t, http.MethodGet, path, "", "")
		if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
			t.Errorf("%s: %d Location %q; want 400 and none", name, rec.Code, rec.Header().Get("Location"))
		}
	}
	if n := len(h.receipts.recorded()); n != 0 {
		t.Errorf("recorded %d clicks", n)
	}
}

func TestUnsubscribePage_GetNeverUnsubscribes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := h.do(t, http.MethodGet, "/u/"+h.signer.Token(tracking.PurposeUnsubscribe, uuid.New()), "", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<form method="post">`) {
		t.Errorf("%d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Security-Policy") == "" {
		t.Error("no CSP on the page")
	}
	if n := len(h.receipts.recorded()); n != 0 {
		t.Errorf("GET recorded %d unsubscribes", n)
	}

	bad := h.do(t, http.MethodGet, "/u/garbage", "", "")
	if bad.Code != http.StatusBadRequest || strings.Contains(bad.Body.String(), "<form") {
		t.Errorf("bad token: %d %s", bad.Code, bad.Body.String())
	}
}

func TestUnsubscribe_Post(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		storeErr   error
		want       int
		wantText   string
		wantErrors float64 // notif_tracking_record_errors_total{kind="unsubscribe"}
	}{
		{"ok", nil, http.StatusOK, "unsubscribed", 0},
		// A refusal is an answer, not a failure.
		{"mandatory", &domain.ValidationError{Field: "category", Msg: "mandatory"}, http.StatusBadRequest, "can&#39;t be turned off", 0},
		{"store down", errors.New("db down"), http.StatusServiceUnavailable, "try again", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.receipts.err = c.storeErr
			id := uuid.New()
			// The RFC 8058 body a mail client sends.
			rec := h.do(t, http.MethodPost, "/u/"+h.signer.Token(tracking.PurposeUnsubscribe, id), "", "List-Unsubscribe=One-Click")
			if rec.Code != c.want || !strings.Contains(rec.Body.String(), c.wantText) {
				t.Errorf("%d %s; want %d containing %q", rec.Code, rec.Body.String(), c.want, c.wantText)
			}
			calls := h.receipts.recorded()
			if len(calls) != 1 || calls[0].kind != "unsubscribe" || calls[0].id != id {
				t.Errorf("calls = %+v", calls)
			}
			if got := trackingErrors(t, h.reg, "unsubscribe"); got != c.wantErrors {
				t.Errorf("tracking errors = %v; want %v", got, c.wantErrors)
			}
		})
	}
}

func TestUnsubscribe_PostBadTokenIsRejected(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// A valid token, for the wrong purpose.
	rec := h.do(t, http.MethodPost, "/u/"+h.signer.Token(tracking.PurposeClick, uuid.New()), "", "List-Unsubscribe=One-Click")
	if rec.Code != http.StatusBadRequest || len(h.receipts.recorded()) != 0 {
		t.Errorf("%d, %d calls", rec.Code, len(h.receipts.recorded()))
	}
}

func TestTrackingRoutesNeedReceipts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	d := h.deps()
	d.Receipts = nil
	d.Registry = prometheus.NewRegistry()
	rec := httptest.NewRecorder()
	New("127.0.0.1:0", d).Handler().ServeHTTP(rec, newReq(t, http.MethodGet, "/t/o/x.gif"))
	if rec.Code != http.StatusNotFound {
		t.Errorf("%d; want 404 without Receipts", rec.Code)
	}

	defer func() {
		if recover() == nil {
			t.Error("Receipts without a Signer didn't panic")
		}
	}()
	d = h.deps()
	d.Signer = nil
	d.Registry = prometheus.NewRegistry()
	New("127.0.0.1:0", d)
}

// flip changes the last character of a base64url string, so it no longer
// verifies.
func flip(s string) string {
	repl := "A"
	if strings.HasSuffix(s, "A") {
		repl = "B"
	}
	return s[:len(s)-1] + repl
}
