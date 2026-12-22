// Package sms sends SMS through MSG91 (primary) and Twilio (secondary), with
// failover between them within one attempt (PLAN §11.3).
//
// Both clients run against cmd/sink by default. Their request and response
// shapes follow the providers' public API docs as of writing; check them
// against the current docs before pointing a base URL at a real provider.
package sms

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"

	"github.com/zeayush/notification-system-go/internal/provider"
)

// MSG91Name is MSG91's provider name.
const MSG91Name = "msg91"

// maxResponse bounds a provider response read into memory.
const maxResponse = 64 << 10

// MSG91Config configures the MSG91 client.
type MSG91Config struct {
	BaseURL string // https://control.msg91.com, or the sink
	AuthKey string
}

// MSG91 sends through MSG91's Flow API. MSG91 renders the text itself from a
// template registered with it (India's DLT rules require one), so our
// rendered body is ignored: only the template ID and its variables are sent,
// from the template's provider_params.msg91.
type MSG91 struct {
	url, key string
	hc       *http.Client
}

// NewMSG91 returns a client.
func NewMSG91(cfg MSG91Config, hc *http.Client) *MSG91 {
	return &MSG91{url: strings.TrimRight(cfg.BaseURL, "/") + "/api/v5/flow", key: cfg.AuthKey, hc: hc}
}

// Name implements provider.Sender.
func (c *MSG91) Name() string { return MSG91Name }

var (
	errNoContent  = errors.New("message has no SMS content")
	errNoTemplate = fmt.Errorf("%w: no provider_params.msg91.template_id", provider.ErrUnsupported)
)

type msg91Request struct {
	TemplateID string              `json:"template_id"`
	ShortURL   string              `json:"short_url"`
	Recipients []map[string]string `json:"recipients"`
}

// msg91Response is both the success and the error body: MSG91 reports some
// errors with HTTP 200, so the type field decides, not the status.
type msg91Response struct {
	Type    string `json:"type"`    // "success" or "error"
	Message string `json:"message"` // the request ID, or the error text
}

// Send implements provider.Sender. ProviderMsgID is MSG91's request ID, which
// its delivery reports carry.
func (c *MSG91) Send(ctx context.Context, m provider.Message) (provider.Result, error) {
	res := provider.Result{Provider: MSG91Name}
	if m.SMS == nil {
		return res, provider.Permanent("sms_no_content", errNoContent)
	}
	params := m.SMS.ProviderParams[MSG91Name]
	if params["template_id"] == "" {
		return res, provider.Permanent("msg91_no_template", errNoTemplate)
	}
	recipient := make(map[string]string, len(params)+1)
	maps.Copy(recipient, params)
	delete(recipient, "template_id")
	recipient["mobiles"] = strings.TrimPrefix(m.SMS.To, "+")
	// Sink-specific: the sink's ledger counts per delivery. MSG91 passes
	// unknown variables through, but check before sending this to the real API.
	recipient["ref"] = m.DeliveryID
	body, err := json.Marshal(msg91Request{TemplateID: params["template_id"], ShortURL: "0", Recipients: []map[string]string{recipient}})
	if err != nil {
		return res, provider.Permanent("msg91_encode", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return res, provider.Permanent("msg91_request", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("authkey", c.key)
	resp, err := c.hc.Do(req)
	if err != nil {
		return res, err // network: retryable, and ambiguous (provider.Classify)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return res, err
	}

	var r msg91Response
	_ = json.Unmarshal(raw, &r) // a non-JSON body falls through to the status
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return res, provider.Permanent("msg91_auth", errors.New(bounded(r.Message)))
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return res, provider.FromHTTP(resp.StatusCode, resp.Header, raw)
	case r.Type == "success" && r.Message != "":
		res.ProviderMsgID = r.Message
		return res, nil
	case r.Type == "error":
		msg := strings.ToLower(r.Message)
		if strings.Contains(msg, "invalid") && (strings.Contains(msg, "mobile") || strings.Contains(msg, "number")) {
			return res, provider.InvalidAddress("msg91_invalid_number", errors.New(bounded(r.Message)))
		}
		return res, provider.Permanent("msg91_error", errors.New(bounded(r.Message)))
	default:
		// 2xx without a request ID: it may have been accepted, and a retry
		// could send it twice. Treat it as accepted; no DLR will match.
		return res, nil
	}
}

func bounded(s string) string {
	const maxLen = 200
	if len(s) > maxLen {
		return s[:maxLen]
	}
	return s
}
