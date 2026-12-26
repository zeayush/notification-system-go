package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/smsenc"
	"github.com/zeayush/notification-system-go/internal/template"
)

func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	var e errorBody
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("error body %s: %v", body, err)
	}
	return e.Code
}

func TestTemplateRoutesNeedAdminScope(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/v1/templates"},
		{http.MethodGet, "/v1/templates/booking_confirmed"},
		{http.MethodPost, "/v1/templates/booking_confirmed/versions"},
		{http.MethodPost, "/v1/templates/booking_confirmed/publish"},
		{http.MethodPost, "/v1/templates/booking_confirmed/preview"},
	} {
		if rec := h.do(t, tc.method, tc.path, h.sendKey, `{}`); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s with a send key: %d, want 403", tc.method, tc.path, rec.Code)
		}
	}
}

func TestCreateTemplateRoute(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := h.do(t, http.MethodPost, "/v1/templates", h.adminKey,
		`{"key":"booking_confirmed","category":"transactional","default_channels":["email","sms"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Location"); got != "/v1/templates/booking_confirmed" {
		t.Errorf("Location = %q", got)
	}
	if len(h.templates.created) != 1 || h.templates.created[0] != "booking_confirmed" {
		t.Errorf("created = %v", h.templates.created)
	}

	rec = h.do(t, http.MethodPost, "/v1/templates", h.adminKey, `{"key":"x","category":"transactional","default_channels":["fax"]}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unknown channel: %d, want 400", rec.Code)
	}

	h.templates.err = fmt.Errorf("create: %w", domain.ErrConflict)
	rec = h.do(t, http.MethodPost, "/v1/templates", h.adminKey, `{"key":"booking_confirmed","category":"transactional","default_channels":["email"]}`)
	if rec.Code != http.StatusConflict {
		t.Errorf("existing key: %d, want 409", rec.Code)
	}
}

func TestGetTemplateRoute(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := h.do(t, http.MethodGet, "/v1/templates/booking_confirmed", h.adminKey, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"versions":[]`) || !strings.Contains(rec.Body.String(), `"active_version":0`) {
		t.Errorf("body %s: want an empty versions array and active_version 0", rec.Body)
	}

	rec = h.do(t, http.MethodGet, "/v1/templates/nope", h.adminKey, "")
	if rec.Code != http.StatusNotFound || errorCode(t, rec.Body.Bytes()) != "template_not_found" {
		t.Errorf("unknown key: %d %s", rec.Code, rec.Body)
	}
	rec = h.do(t, http.MethodGet, "/v1/templates/Bad-Key", h.adminKey, "")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("malformed key: %d, want 400", rec.Code)
	}
}

func TestCreateVersionRoute(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.templates.warnings = []template.Warning{{Channel: domain.ChannelSMS, Locale: "en", Code: template.WarnSMSUCS2, Msg: "ucs2"}}
	rec := h.do(t, http.MethodPost, "/v1/templates/booking_confirmed/versions", h.adminKey, `{"sources":[
		{"channel":"sms","locale":"en","body_text":"Booking {{.reservation_id}}","required_vars":["reservation_id"],
		 "provider_params":{"msg91":{"template_id":"1107"}}}]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var resp createVersionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Version != 1 || len(resp.Warnings) != 1 || resp.Warnings[0].Code != template.WarnSMSUCS2 {
		t.Errorf("response = %+v", resp)
	}
	src := h.templates.versions[0][0]
	if src.Channel != domain.ChannelSMS || src.BodyText != "Booking {{.reservation_id}}" ||
		src.ProviderParams["msg91"]["template_id"] != "1107" || src.RequiredVars[0] != "reservation_id" {
		t.Errorf("source passed on = %+v", src)
	}

	many := strings.TrimSuffix(strings.Repeat(`{"channel":"sms"},`, maxSources+1), ",")
	rec = h.do(t, http.MethodPost, "/v1/templates/booking_confirmed/versions", h.adminKey, `{"sources":[`+many+`]}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("too many sources: %d, want 400", rec.Code)
	}
}

func TestPublishRoute(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := h.do(t, http.MethodPost, "/v1/templates/booking_confirmed/publish", h.adminKey, `{"version":2}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if want := `{"key":"booking_confirmed","active_version":2,"effective_within_seconds":5}`; rec.Body.String() != want {
		t.Errorf("body = %s, want %s", rec.Body, want)
	}

	h.templates.err = domain.ErrNotFound
	if rec := h.do(t, http.MethodPost, "/v1/templates/booking_confirmed/publish", h.adminKey, `{"version":9}`); rec.Code != http.StatusNotFound {
		t.Errorf("missing version: %d, want 404", rec.Code)
	}
}

func TestPreviewRoute(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.templates.previews = []template.Preview{
		{Channel: domain.ChannelEmail, Err: "missing template data: amount_paise"},
		{Channel: domain.ChannelSMS, Rendered: template.Rendered{
			Locale: "en", Body: "Booking R1 confirmed", Segments: 1, Encoding: smsenc.GSM7,
		}},
	}
	rec := h.do(t, http.MethodPost, "/v1/templates/booking_confirmed/preview", h.adminKey,
		`{"data":{"reservation_id":"R1","amount_paise":845000}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}

	v := h.templates.lastVars
	if n, ok := v.Data["amount_paise"].(json.Number); !ok || n.String() != "845000" {
		t.Errorf("amount_paise = %#v, want json.Number 845000 (no float64 rounding)", v.Data["amount_paise"])
	}
	if v.User.Locale != "en" || v.User.Timezone != "Asia/Kolkata" || v.Meta.UnsubscribeURL != "" {
		t.Errorf("vars = %+v, want the defaults and no unsubscribe URL", v)
	}

	var resp previewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Channels) != 2 {
		t.Fatalf("channels = %+v", resp.Channels)
	}
	if email := resp.Channels[0]; email.Error == "" || email.Rendered != nil {
		t.Errorf("failed channel = %+v, want an error and no rendered output", email)
	}
	if sms := resp.Channels[1]; sms.Rendered == nil || sms.Rendered.Encoding != "gsm7" || sms.Rendered.Segments != 1 || sms.Warnings == nil {
		t.Errorf("sms channel = %+v", sms)
	}

	for body, field := range map[string]string{
		`{"locale":"english please"}`:          "locale",
		`{"user":{"timezone":"Mars/Olympus"}}`: "user.timezone",
	} {
		rec := h.do(t, http.MethodPost, "/v1/templates/booking_confirmed/preview", h.adminKey, body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), field) {
			t.Errorf("%s: %d %s, want 400 naming %s", body, rec.Code, rec.Body, field)
		}
	}
}

// Template bodies get 256 KB; every other route keeps 64 KB.
func TestBodyLimitsPerRouteGroup(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	big := strings.Repeat("x", 100<<10)

	rec := h.do(t, http.MethodPost, "/v1/templates/booking_confirmed/versions", h.adminKey,
		`{"sources":[{"channel":"sms","locale":"en","body_text":"`+big+`"}]}`)
	if rec.Code != http.StatusCreated {
		t.Errorf("100 KB template version: %d %s, want 201", rec.Code, rec.Body)
	}
	rec = h.do(t, http.MethodPut, "/v1/users/u1", h.sendKey, `{"name":"`+big+`"}`)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("100 KB user body: %d, want 413", rec.Code)
	}
	rec = h.do(t, http.MethodPost, "/v1/templates/booking_confirmed/versions", h.adminKey,
		`{"sources":[{"channel":"sms","body_text":"`+strings.Repeat("x", 300<<10)+`"}]}`)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("300 KB template version: %d, want 413", rec.Code)
	}
}
