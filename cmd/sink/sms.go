package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/zeayush/notification-system-go/internal/receipts"
)

// The sink's SMS fakes: MSG91's Flow API and Twilio's Messages API, each
// reporting delivery back to the API as the real provider would.
//
//   - A number containing "0000000" is invalid: MSG91 answers HTTP 200 with
//     {"type":"error"} (its habit), Twilio a 400 with code 21211.
//   - The "msg91" and "twilio" knobs reject requests (error_status, default
//     503) and set dlr_delay_ms, the delay before the delivery report.
//   - MSG91's DLR goes to -msg91-dlr-url (the API's /webhooks/msg91/{secret});
//     Twilio's to the message's StatusCallback, signed with -twilio-token.
//   - The ledger counts each accepted message under its delivery ID: MSG91's
//     "ref" variable, or the d parameter of Twilio's StatusCallback.
const (
	maxSMSBody  = 64 << 10
	invalidMark = "0000000"
	dlrTimeout  = 5 * time.Second
)

// smsFakes holds what the SMS fakes share.
type smsFakes struct {
	l           *ledger
	k           *knobs
	log         *slog.Logger
	hc          *http.Client
	msg91DLRURL string // "": MSG91 DLRs are not sent
	twilioToken string // signs Twilio callbacks
	// callbackBase, if set, replaces the scheme and host of Twilio's
	// StatusCallback when the sink calls it: in compose the callback names
	// the public URL (localhost) but the sink must reach the API as lb:8080.
	// The signature still covers the original URL, which is the one the API
	// rebuilds from PUBLIC_URL.
	callbackBase string
}

func (s *smsFakes) routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v5/flow", s.msg91)
	mux.HandleFunc("POST /2010-04-01/Accounts/{sid}/Messages.json", s.twilio)
}

func (s *smsFakes) msg91(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("authkey") == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"type": "error", "message": "Authentication failure"})
		return
	}
	var req struct {
		TemplateID string              `json:"template_id"`
		Recipients []map[string]string `json:"recipients"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSMSBody)).Decode(&req); err != nil ||
		req.TemplateID == "" || len(req.Recipients) != 1 || req.Recipients[0]["ref"] == "" {
		writeJSON(w, http.StatusOK, map[string]string{"type": "error", "message": "template_id and one recipient with ref are required"})
		return
	}
	rcpt := req.Recipients[0]
	if strings.Contains(rcpt["mobiles"], invalidMark) {
		writeJSON(w, http.StatusOK, map[string]string{"type": "error", "message": "Invalid mobile number"})
		return
	}
	if status := s.k.apply(r.Context(), "msg91"); status != 0 {
		writeJSON(w, status, map[string]string{"type": "error", "message": "injected failure"})
		return
	}
	reqID := randomHex(12)
	s.l.record(rcpt["ref"])
	writeJSON(w, http.StatusOK, map[string]string{"type": "success", "message": reqID})

	if s.msg91DLRURL == "" {
		return
	}
	dlr, _ := json.Marshal([]map[string]any{{
		"requestId": reqID,
		"report":    []map[string]string{{"number": rcpt["mobiles"], "status": "1", "desc": "DELIVERED", "date": time.Now().UTC().Format(time.DateTime)}},
	}})
	s.later(s.k.get("msg91").DLRDelayMS, func(ctx context.Context) (*http.Request, error) { //nolint:contextcheck // the report outlives this request
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.msg91DLRURL, bytes.NewReader(dlr))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return req, err
	})
}

func (s *smsFakes) twilio(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := r.BasicAuth(); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"code": 20003, "message": "Authenticate", "status": 401})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSMSBody)
	if err := r.ParseForm(); err != nil || r.PostForm.Get("To") == "" || r.PostForm.Get("Body") == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"code": 21602, "message": "To and Body are required", "status": 400})
		return
	}
	to := r.PostForm.Get("To")
	if strings.Contains(to, invalidMark) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"code": 21211, "message": "The 'To' number is not a valid phone number.", "status": 400})
		return
	}
	if status := s.k.apply(r.Context(), "twilio"); status != 0 {
		writeJSON(w, status, map[string]any{"code": 20500, "message": "injected failure", "status": status})
		return
	}
	sid := "SM" + randomHex(16)
	callback := r.PostForm.Get("StatusCallback")
	id := sid
	if u, err := url.Parse(callback); err == nil && u.Query().Get("d") != "" {
		id = u.Query().Get("d")
	}
	s.l.record(id)
	writeJSON(w, http.StatusCreated, map[string]string{"sid": sid, "status": "queued"})

	if callback == "" {
		return
	}
	form := url.Values{"MessageSid": {sid}, "MessageStatus": {"delivered"}, "To": {to}}
	sig := receipts.TwilioSignature(s.twilioToken, callback, form)
	target := rebase(callback, s.callbackBase)
	s.later(s.k.get("twilio").DLRDelayMS, func(ctx context.Context) (*http.Request, error) { //nolint:contextcheck // the report outlives this request
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode())) //nolint:gosec // a local fake calling back the URL its caller asked for, as Twilio does
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("X-Twilio-Signature", sig)
		}
		return req, err
	})
}

// later sends a delivery report after delayMS, best effort: a fake
// provider's report that fails is logged, not retried.
func (s *smsFakes) later(delayMS int, build func(context.Context) (*http.Request, error)) {
	time.AfterFunc(time.Duration(delayMS)*time.Millisecond, func() {
		ctx, cancel := context.WithTimeout(context.Background(), dlrTimeout)
		defer cancel()
		req, err := build(ctx)
		if err != nil {
			s.log.Warn("build delivery report", slog.String("err", err.Error()))
			return
		}
		resp, err := s.hc.Do(req)
		if err != nil {
			s.log.Warn("send delivery report", slog.String("host", req.URL.Host), slog.String("err", err.Error()))
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 300 {
			s.log.Warn("delivery report refused", slog.String("path", req.URL.Path), slog.Int("status", resp.StatusCode))
		}
	})
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// rebase returns raw with base's scheme and host, or raw unchanged if base is
// empty or either doesn't parse.
func rebase(raw, base string) string {
	if base == "" {
		return raw
	}
	u, err := url.Parse(raw)
	b, berr := url.Parse(base)
	if err != nil || berr != nil || b.Host == "" {
		return raw
	}
	u.Scheme, u.Host = b.Scheme, b.Host
	return u.String()
}
