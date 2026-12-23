package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/zeayush/notification-system-go/internal/channel/sms"
	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/receipts"
)

// callbacks records the delivery reports the fakes send.
type callbacks struct {
	srv *httptest.Server
	got chan *http.Request
	raw chan []byte
}

func newCallbacks(t *testing.T) *callbacks {
	t.Helper()
	c := &callbacks{got: make(chan *http.Request, 4), raw: make(chan []byte, 4)}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.got <- r
		c.raw <- b
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *callbacks) next(t *testing.T) (*http.Request, []byte) {
	t.Helper()
	select {
	case r := <-c.got:
		return r, <-c.raw
	case <-time.After(5 * time.Second):
		t.Fatal("no delivery report")
		return nil, nil
	}
}

// newSMSSink serves the SMS fakes, reporting to cb, and returns its URL.
func newSMSSink(t *testing.T, cb *callbacks) (string, *ledger, *knobs) {
	t.Helper()
	l, k := newLedger(), newKnobs()
	mux := http.NewServeMux()
	(&smsFakes{
		l: l, k: k, log: slog.New(slog.DiscardHandler), hc: cb.srv.Client(),
		msg91DLRURL: cb.srv.URL + "/webhooks/msg91/secret", twilioToken: "tok",
	}).routes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, l, k
}

func smsTo(to string, params map[string]map[string]string) provider.Message {
	return provider.Message{DeliveryID: "d-1", SMS: &provider.SMSContent{To: to, Body: "hello", ProviderParams: params}}
}

var tplParams = map[string]map[string]string{"msg91": {"template_id": "t1", "name": "Asha"}}

func TestSMSSink_MSG91(t *testing.T) {
	t.Parallel()
	cb := newCallbacks(t)
	base, l, _ := newSMSSink(t, cb)
	c := sms.NewMSG91(sms.MSG91Config{BaseURL: base, AuthKey: "k"}, http.DefaultClient)

	res, err := c.Send(t.Context(), smsTo("+919812345678", tplParams))
	if err != nil || res.ProviderMsgID == "" {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if s := l.summary(); s.Received != 1 {
		t.Errorf("ledger %+v", s)
	}
	r, body := cb.next(t)
	if r.URL.Path != "/webhooks/msg91/secret" {
		t.Errorf("DLR went to %s", r.URL.Path)
	}
	rs, err := receipts.ParseMSG91(body)
	if err != nil || len(rs) != 1 || rs[0].MsgID != res.ProviderMsgID || rs[0].Status != "DELIVERED" {
		t.Errorf("DLR %s → %+v, %v", body, rs, err)
	}

	_, err = c.Send(t.Context(), smsTo("+910000000001", tplParams))
	if k, _ := provider.Classify(err); err == nil || k != provider.KindInvalidAddress {
		t.Errorf("invalid number: %v (%s)", err, k)
	}
}

func TestSMSSink_Twilio(t *testing.T) {
	t.Parallel()
	cb := newCallbacks(t)
	base, l, _ := newSMSSink(t, cb)
	c := sms.NewTwilio(sms.TwilioConfig{
		BaseURL: base, AccountSID: "ACsink", AuthToken: "tok", From: "+15005550006", CallbackBase: cb.srv.URL,
	}, http.DefaultClient)

	res, err := c.Send(t.Context(), smsTo("+919812345678", nil))
	if err != nil || len(res.ProviderMsgID) != 34 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if s := l.summary(); s.Unique != 1 {
		t.Errorf("ledger %+v", s)
	}
	r, body := cb.next(t)
	form, _ := url.ParseQuery(string(body))
	fullURL := cb.srv.URL + r.URL.RequestURI()
	if !receipts.VerifyTwilio("tok", fullURL, form, r.Header.Get("X-Twilio-Signature")) {
		t.Error("the callback's signature doesn't verify")
	}
	if r.URL.Query().Get("d") != "d-1" || form.Get("MessageStatus") != "delivered" || form.Get("MessageSid") != res.ProviderMsgID {
		t.Errorf("callback %s %v", r.URL, form)
	}

	_, err = c.Send(t.Context(), smsTo("+10000000002", nil))
	if k, _ := provider.Classify(err); err == nil || k != provider.KindInvalidAddress {
		t.Errorf("invalid number: %v (%s)", err, k)
	}
}

func TestSMSSink_KnobFailsOver(t *testing.T) {
	t.Parallel()
	cb := newCallbacks(t)
	base, _, k := newSMSSink(t, cb)
	k.set("msg91", knob{ErrorRate: 1})
	m91 := sms.NewMSG91(sms.MSG91Config{BaseURL: base, AuthKey: "k"}, http.DefaultClient)
	tw := sms.NewTwilio(sms.TwilioConfig{BaseURL: base, AccountSID: "AC", AuthToken: "tok", From: "+15005550006"}, http.DefaultClient)
	res, err := sms.NewFailover(m91, tw, provider.NewMetrics(prometheus.NewRegistry())).Send(t.Context(), smsTo("+919812345678", tplParams))
	if err != nil || res.Provider != sms.TwilioName || res.FailoverFrom != sms.MSG91Name {
		t.Fatalf("res %+v, err %v", res, err)
	}
}

func TestRebase(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ raw, base, want string }{
		{"http://localhost:8080/webhooks/twilio/status?d=x", "http://lb:8080", "http://lb:8080/webhooks/twilio/status?d=x"},
		{"https://abc.trycloudflare.com/webhooks/twilio/status?d=x", "", "https://abc.trycloudflare.com/webhooks/twilio/status?d=x"},
		{"http://localhost:8080/p", "not a url", "http://localhost:8080/p"},
	} {
		if got := rebase(c.raw, c.base); got != c.want {
			t.Errorf("rebase(%q, %q) = %q, want %q", c.raw, c.base, got, c.want)
		}
	}
}
