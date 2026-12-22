package sms

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/provider/providertest"
)

func smsMessage(params map[string]map[string]string) provider.Message {
	return provider.Message{
		DeliveryID: "d-1",
		SMS:        &provider.SMSContent{To: "+919812345678", Body: "Booking R1 confirmed", ProviderParams: params},
	}
}

var msg91Params = map[string]map[string]string{"msg91": {"template_id": "tpl_1", "reservation_id": "R1"}}

// captured is the last request a test server received.
type captured struct {
	mu     sync.Mutex
	path   string
	header http.Header
	body   []byte
}

func (c *captured) get() (path string, header http.Header, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.path, c.header, c.body
}

// serve answers every request with status and body, and captures it.
func serve(t *testing.T, status int, body string) (*httptest.Server, *captured) {
	t.Helper()
	c := &captured{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.path, c.header, c.body = r.URL.Path, r.Header.Clone(), b
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, c
}

func kindOf(err error) provider.Kind {
	k, _ := provider.Classify(err)
	return k
}

func TestMSG91_Success(t *testing.T) {
	t.Parallel()
	srv, rec := serve(t, 200, `{"type":"success","message":"3763646c3058313530393233"}`)
	c := NewMSG91(MSG91Config{BaseURL: srv.URL, AuthKey: "k-secret"}, srv.Client())
	res, err := c.Send(t.Context(), smsMessage(msg91Params))
	if err != nil || res.ProviderMsgID != "3763646c3058313530393233" || res.Provider != MSG91Name {
		t.Fatalf("res %+v, err %v", res, err)
	}
	path, header, body := rec.get()
	if path != "/api/v5/flow" || header.Get("authkey") != "k-secret" {
		t.Errorf("path %q authkey %q", path, header.Get("authkey"))
	}
	var got msg91Request
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	r := got.Recipients[0]
	if got.TemplateID != "tpl_1" || r["mobiles"] != "919812345678" || r["reservation_id"] != "R1" ||
		r["ref"] != "d-1" || r["template_id"] != "" {
		t.Errorf("body = %s", body)
	}
}

func TestMSG91_Errors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		body   string
		want   provider.Kind
	}{
		{"error with 200", 200, `{"type":"error","message":"Template not approved"}`, provider.KindPermanent},
		{"invalid number with 200", 200, `{"type":"error","message":"Invalid mobile number"}`, provider.KindInvalidAddress},
		{"auth", 401, `{"type":"error","message":"Authentication failure"}`, provider.KindPermanent},
		{"5xx", 503, `upstream down`, provider.KindRetryable},
		{"429", 429, `{"type":"error","message":"slow down"}`, provider.KindRetryable},
	}
	for _, tc := range cases {
		srv, _ := serve(t, tc.status, tc.body)
		_, err := NewMSG91(MSG91Config{BaseURL: srv.URL, AuthKey: "k-secret"}, srv.Client()).Send(t.Context(), smsMessage(msg91Params))
		if err == nil || kindOf(err) != tc.want {
			t.Errorf("%s: %v (%s); want %s", tc.name, err, kindOf(err), tc.want)
		}
	}
}

func TestMSG91_NoTemplateIsUnsupported(t *testing.T) {
	t.Parallel()
	srv, rec := serve(t, 200, `{}`)
	_, err := NewMSG91(MSG91Config{BaseURL: srv.URL}, srv.Client()).Send(t.Context(), smsMessage(nil))
	if !errors.Is(err, provider.ErrUnsupported) || kindOf(err) != provider.KindPermanent {
		t.Fatalf("err = %v", err)
	}
	if path, _, _ := rec.get(); path != "" {
		t.Error("called MSG91 without a template")
	}
}

func TestTwilio_Success(t *testing.T) {
	t.Parallel()
	srv, rec := serve(t, 201, `{"sid":"SM123","status":"queued"}`)
	c := NewTwilio(TwilioConfig{
		BaseURL: srv.URL, AccountSID: "AC1", AuthToken: "tok", From: "+15005550006", CallbackBase: "https://notify.example/",
	}, srv.Client())
	res, err := c.Send(t.Context(), smsMessage(nil))
	if err != nil || res.ProviderMsgID != "SM123" {
		t.Fatalf("res %+v, err %v", res, err)
	}
	path, header, body := rec.get()
	if path != "/2010-04-01/Accounts/AC1/Messages.json" {
		t.Errorf("path %q", path)
	}
	if u, p, ok := (&http.Request{Header: header}).BasicAuth(); !ok || u != "AC1" || p != "tok" {
		t.Errorf("basic auth %q %q %v", u, p, ok)
	}
	form, _ := url.ParseQuery(string(body))
	if form.Get("To") != "+919812345678" || form.Get("From") != "+15005550006" || form.Get("Body") != "Booking R1 confirmed" ||
		form.Get("StatusCallback") != "https://notify.example/webhooks/twilio/status?d=d-1" {
		t.Errorf("form = %v", form)
	}
}

func TestTwilio_Errors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		status int
		body   string
		want   provider.Kind
	}{
		{400, `{"code":21211,"message":"The 'To' number is not valid","status":400}`, provider.KindInvalidAddress},
		{400, `{"code":21610,"message":"Attempt to send to unsubscribed recipient","status":400}`, provider.KindInvalidAddress},
		{400, `{"code":21608,"message":"unverified","status":400}`, provider.KindPermanent},
		{429, `{"code":20429,"message":"Too Many Requests","status":429}`, provider.KindRetryable},
		{500, `{"code":20500,"message":"Internal Server Error","status":500}`, provider.KindRetryable},
		{400, `{"code":21602,"message":"Message body is required","status":400}`, provider.KindPermanent},
	}
	for _, tc := range cases {
		srv, _ := serve(t, tc.status, tc.body)
		_, err := NewTwilio(TwilioConfig{BaseURL: srv.URL, AccountSID: "AC1"}, srv.Client()).Send(t.Context(), smsMessage(nil))
		if err == nil || kindOf(err) != tc.want {
			t.Errorf("%s: %v (%s); want %s", tc.body, err, kindOf(err), tc.want)
		}
	}
}

func newFailover(primary, secondary *providertest.Scripted) *Failover {
	return NewFailover(primary, secondary, provider.NewMetrics(prometheus.NewRegistry()))
}

var (
	errRetry = provider.Retryable("http_503", 0, errors.New("down"))
	errPerm  = provider.Permanent("http_400", errors.New("bad"))
)

func TestFailover(t *testing.T) {
	t.Parallel()
	ok := providertest.Step{}
	cases := []struct {
		name           string
		primary, sec   providertest.Step
		wantProvider   string
		wantFrom       string
		wantSecCalls   int
		wantErr        bool
		wantKind       provider.Kind
	}{
		{name: "primary ok", primary: ok, sec: ok, wantProvider: "msg91", wantSecCalls: 0},
		{name: "primary retryable", primary: providertest.Step{Err: errRetry}, sec: ok, wantProvider: "twilio", wantFrom: "msg91", wantSecCalls: 1},
		{name: "primary open", primary: providertest.Step{Err: &provider.OpenError{Provider: "msg91"}}, sec: ok, wantProvider: "twilio", wantFrom: "msg91", wantSecCalls: 1},
		{name: "primary unsupported", primary: providertest.Step{Err: provider.Permanent("msg91_no_template", errNoTemplate)}, sec: ok, wantProvider: "twilio", wantFrom: "msg91", wantSecCalls: 1},
		{name: "primary permanent", primary: providertest.Step{Err: errPerm}, sec: ok, wantSecCalls: 0, wantErr: true, wantKind: provider.KindPermanent},
		{name: "both retryable", primary: providertest.Step{Err: errRetry}, sec: providertest.Step{Err: errRetry}, wantSecCalls: 1, wantErr: true, wantKind: provider.KindRetryable},
		{name: "retryable then permanent", primary: providertest.Step{Err: errRetry}, sec: providertest.Step{Err: errPerm}, wantSecCalls: 1, wantErr: true, wantKind: provider.KindRetryable},
		{name: "unsupported then retryable", primary: providertest.Step{Err: provider.Permanent("msg91_no_template", errNoTemplate)}, sec: providertest.Step{Err: errRetry}, wantSecCalls: 1, wantErr: true, wantKind: provider.KindRetryable},
	}
	for _, tc := range cases {
		p, s := providertest.New("msg91", tc.primary), providertest.New("twilio", tc.sec)
		res, err := newFailover(p, s).Send(t.Context(), smsMessage(nil))
		if got := len(s.Calls()); got != tc.wantSecCalls {
			t.Errorf("%s: secondary called %d times", tc.name, got)
		}
		if tc.wantErr {
			if err == nil || kindOf(err) != tc.wantKind {
				t.Errorf("%s: err %v (%s); want %s", tc.name, err, kindOf(err), tc.wantKind)
			}
			continue
		}
		if err != nil || res.Provider != tc.wantProvider || res.FailoverFrom != tc.wantFrom {
			t.Errorf("%s: res %+v, err %v", tc.name, res, err)
		}
	}
}
