package sms

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/zeayush/notification-system-go/internal/provider"
)

// TwilioName is Twilio's provider name.
const TwilioName = "twilio"

// TwilioConfig configures the Twilio client.
type TwilioConfig struct {
	BaseURL    string // https://api.twilio.com, or the sink
	AccountSID string
	AuthToken  string
	From       string // E.164
	// CallbackBase is PUBLIC_URL: status callbacks go to
	// {CallbackBase}/webhooks/twilio/status?d={delivery_id}.
	CallbackBase string
}

// Twilio sends our rendered body through Twilio's Messages API.
type Twilio struct {
	cfg TwilioConfig
	url string
	hc  *http.Client
}

// NewTwilio returns a client.
func NewTwilio(cfg TwilioConfig, hc *http.Client) *Twilio {
	u := strings.TrimRight(cfg.BaseURL, "/") + "/2010-04-01/Accounts/" + url.PathEscape(cfg.AccountSID) + "/Messages.json"
	cfg.CallbackBase = strings.TrimRight(cfg.CallbackBase, "/")
	return &Twilio{cfg: cfg, url: u, hc: hc}
}

// Name implements provider.Sender.
func (c *Twilio) Name() string { return TwilioName }

// twilioResponse is the success body ({"sid": "SM…"}) and the error body
// ({"code": 21211, "message": "…", "status": 400}).
type twilioResponse struct {
	SID     string `json:"sid"`
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Twilio error codes (https://www.twilio.com/docs/api/errors).
const (
	twilioInvalidTo     = 21211 // 'To' is not a valid phone number
	twilioNotMobile     = 21614 // 'To' is not a mobile number
	twilioUnsubscribed  = 21610 // the recipient replied STOP
	twilioUnverified    = 21608 // trial account: the number isn't verified
	twilioTooManyReqs   = 20429
	twilioAuthFailed    = 20003 // authentication failed
)

// Send implements provider.Sender. ProviderMsgID is the message SID. The
// status callback carries the delivery ID, so its receipts never need the
// SID to find the delivery.
func (c *Twilio) Send(ctx context.Context, m provider.Message) (provider.Result, error) {
	res := provider.Result{Provider: TwilioName}
	if m.SMS == nil {
		return res, provider.Permanent("sms_no_content", errNoContent)
	}
	form := url.Values{
		"To":             {m.SMS.To},
		"From":           {c.cfg.From},
		"Body":           {m.SMS.Body},
		"StatusCallback": {c.cfg.CallbackBase + "/webhooks/twilio/status?d=" + url.QueryEscape(m.DeliveryID)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, strings.NewReader(form.Encode()))
	if err != nil {
		return res, provider.Permanent("twilio_request", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(c.cfg.AccountSID, c.cfg.AuthToken)
	resp, err := c.hc.Do(req)
	if err != nil {
		return res, err // network: retryable, and ambiguous
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return res, err
	}

	var r twilioResponse
	_ = json.Unmarshal(raw, &r)
	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		res.ProviderMsgID = r.SID
		return res, nil
	}
	return res, twilioError(resp.StatusCode, resp.Header, r, raw)
}

// twilioError maps a failed response by Twilio's error code first, then the
// HTTP status.
func twilioError(status int, h http.Header, r twilioResponse, raw []byte) error {
	code := "twilio_" + strconv.Itoa(r.Code)
	var cause error
	if r.Message != "" {
		cause = errors.New(bounded(r.Message))
	}
	switch r.Code {
	case twilioInvalidTo, twilioNotMobile, twilioUnsubscribed:
		return provider.InvalidAddress(code, cause)
	case twilioUnverified, twilioAuthFailed:
		return provider.Permanent(code, cause)
	case twilioTooManyReqs:
		return provider.Retryable(code, provider.RetryAfter(h), cause)
	}
	return provider.FromHTTP(status, h, raw)
}
