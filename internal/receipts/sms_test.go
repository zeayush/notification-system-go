package receipts

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // Twilio's scheme
	"encoding/base64"
	"log/slog"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/platform/run"
)

func TestParseMSG91(t *testing.T) {
	t.Parallel()
	body := `[
	  {"requestId":"req-1","report":[
	    {"number":"919812345678","status":"1","desc":"DELIVERED","date":"2026-05-01 12:00:01"},
	    {"number":"919812345679","status":"16","desc":"REJECTED"}]},
	  {"requestId":"req-2","report":[{"number":"919812345670","status":"8","desc":"SUBMITTED"}]},
	  {"requestId":"req-3","report":[{"number":"919812345671","status":"2"}]}
	]`
	got, err := ParseMSG91([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		id     string
		status domain.Status
	}{
		{"req-1", domain.StatusDelivered}, {"req-1", domain.StatusFailed}, {"req-2", ""}, {"req-3", domain.StatusFailed},
	}
	if len(got) != len(want) {
		t.Fatalf("%d receipts", len(got))
	}
	for i, w := range want {
		if got[i].MsgID != w.id || got[i].Status != w.status {
			t.Errorf("%d: %s %q; want %s %q", i, got[i].MsgID, got[i].Status, w.id, w.status)
		}
	}
	for _, bad := range []string{`{}`, `not json`, `[{"report":[]}]`} {
		if _, err := ParseMSG91([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

// byMsgStore answers AdvanceByProviderMsg with res.
type byMsgStore struct {
	fakeStore
	res domain.Advance
}

func (f *byMsgStore) AdvanceByProviderMsg(_ context.Context, _, _ string, to domain.Status, ev domain.Event) (domain.Advance, error) {
	f.events = append(f.events, ev)
	f.tos = append(f.tos, to)
	return f.res, nil
}

func byMsgService(st *byMsgStore) *Service {
	return New(st, clock.NewManual(t0), slog.New(slog.DiscardHandler), NewMetrics(prometheus.NewRegistry()))
}

func TestProviderReceipts(t *testing.T) {
	t.Parallel()
	rs := []ProviderReceipt{
		{MsgID: "req-1", Status: domain.StatusDelivered},
		{MsgID: "req-2", Status: ""}, // intermediate: ignored
		{MsgID: "req-3", Status: domain.StatusFailed},
	}
	st := &byMsgStore{res: domain.Moved}
	svc := byMsgService(st)
	if err := svc.ProviderReceipts(t.Context(), "msg91", rs); err != nil {
		t.Fatal(err)
	}
	if len(st.events) != 2 || st.tos[0] != domain.StatusDelivered || st.tos[1] != domain.StatusFailed ||
		st.events[1].Type != domain.EventFailed || st.events[0].Provider != "msg91" {
		t.Errorf("tos %v events %+v", st.tos, st.events)
	}
	if len(st.parked) != 0 {
		t.Error("moved receipts were parked")
	}

	// The receipt race: no delivery has the request ID yet.
	st = &byMsgStore{res: domain.NotFound}
	if err := byMsgService(st).ProviderReceipts(t.Context(), "msg91", rs[:1]); err != nil {
		t.Fatal(err)
	}
	if len(st.parked) != 1 || st.parked[0].ProviderMsgID != "req-1" || st.parked[0].DeliveryID != uuid.Nil ||
		st.parked[0].EventRecorded || st.parked[0].Provider != "msg91" {
		t.Errorf("parked %+v", st.parked)
	}
}

func twilioSig(token, u string, form url.Values) string {
	// Built independently of VerifyTwilio: the concatenation spelled out.
	s := u + "Body" + form.Get("Body") + "MessageSid" + form.Get("MessageSid") + "MessageStatus" + form.Get("MessageStatus")
	mac := hmac.New(sha1.New, []byte(token))
	mac.Write([]byte(s))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func TestVerifyTwilio(t *testing.T) {
	t.Parallel()
	u := "https://notify.example/webhooks/twilio/status?d=0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	form := url.Values{"MessageStatus": {"delivered"}, "MessageSid": {"SM1"}, "Body": {"hi"}}
	sig := twilioSig("tok", u, form)
	if !VerifyTwilio("tok", u, form, sig) {
		t.Fatal("a valid signature failed")
	}
	tampered := url.Values{"MessageStatus": {"failed"}, "MessageSid": {"SM1"}, "Body": {"hi"}}
	if VerifyTwilio("tok", u, tampered, sig) {
		t.Error("a changed parameter verified")
	}
	if VerifyTwilio("other", u, form, sig) || VerifyTwilio("tok", u+"&x=1", form, sig) || VerifyTwilio("tok", u, form, "") {
		t.Error("a wrong token, URL or empty signature verified")
	}
}

func TestTwilioStatus(t *testing.T) {
	t.Parallel()
	cases := map[string]domain.Status{"delivered": domain.StatusDelivered, "undelivered": domain.StatusFailed, "failed": domain.StatusFailed}
	for status, want := range cases {
		st := &fakeStore{advance: domain.Moved}
		if err := newService(st).TwilioStatus(t.Context(), uuid.New(), status, "30003"); err != nil {
			t.Fatal(err)
		}
		if st.tos[0] != want || st.events[0].Provider != "twilio" || st.events[0].Meta["error_code"] != "30003" {
			t.Errorf("%s → %s %+v", status, st.tos[0], st.events[0])
		}
	}
	st := &fakeStore{advance: domain.Moved}
	if err := newService(st).TwilioStatus(t.Context(), uuid.New(), "sent", ""); err != nil || len(st.events) != 0 {
		t.Errorf("sent: err %v, %d events; want ignored", err, len(st.events))
	}

	// A callback before the worker's outcome is parked under twilio.
	st = &fakeStore{advance: domain.NotYetSent}
	if err := newService(st).TwilioStatus(t.Context(), uuid.New(), "delivered", ""); err != nil {
		t.Fatal(err)
	}
	if len(st.parked) != 1 || st.parked[0].Provider != "twilio" || !st.parked[0].EventRecorded {
		t.Errorf("parked %+v", st.parked)
	}
}

type fakeReconcileStore struct {
	results []domain.ReconcileStats
	calls   int
}

func (f *fakeReconcileStore) ReconcilePending(context.Context, int, time.Duration) (domain.ReconcileStats, error) {
	r := f.results[min(f.calls, len(f.results)-1)]
	f.calls++
	return r, nil
}

func TestReconciler_PassStopsOnAShortBatch(t *testing.T) {
	t.Parallel()
	st := &fakeReconcileStore{results: []domain.ReconcileStats{
		{Seen: 10, Applied: 10},
		{Seen: 10, Applied: 9, Dropped: map[string]int{"msg91": 1}},
		{Seen: 3, Applied: 3},
	}}
	reg := prometheus.NewRegistry()
	r := NewReconciler(st, ReconcilerConfig{Every: time.Second, Batch: 10, MaxAge: time.Minute},
		slog.New(slog.DiscardHandler), run.NewMetrics(reg), reg)
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st.calls != 3 {
		t.Errorf("%d batches; want 3", st.calls)
	}
	if n := testutil.ToFloat64(r.applied); n != 22 {
		t.Errorf("applied %v", n)
	}
	if n := testutil.ToFloat64(r.dropped.WithLabelValues("msg91")); n != 1 {
		t.Errorf("dropped %v", n)
	}
}
