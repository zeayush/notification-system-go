// Package sinksender is a provider.Sender that posts the whole message as
// JSON to cmd/sink's generic endpoint. It lets the pipeline run end to end
// before any real channel exists, and stays as the "sink" provider for
// benchmarks that should measure the pipeline, not a provider's wire format.
package sinksender

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/zeayush/notification-system-go/internal/provider"
)

// maxResponse bounds how much of a response is read.
const maxResponse = 64 << 10

// Sender posts to {base}/generic/{channel}.
type Sender struct {
	name string
	base string
	hc   *http.Client
}

// New returns a Sender called name (the metric label) posting to baseURL.
// hc should have no overall timeout: the worker bounds each send with its
// context.
func New(name, baseURL string, hc *http.Client) (*Sender, error) {
	u, err := url.Parse(baseURL)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return nil, fmt.Errorf("sinksender: base URL must be absolute, got %q", baseURL)
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	return &Sender{name: name, base: strings.TrimRight(baseURL, "/"), hc: hc}, nil
}

// Name implements provider.Sender.
func (s *Sender) Name() string { return s.name }

// response is what cmd/sink answers on success.
type response struct {
	ID string `json:"id"`
}

// Send implements provider.Sender. Non-2xx answers are classified by
// provider.FromHTTP; transport errors are retryable (and ambiguous: the sink
// may have recorded the message before the connection broke).
func (s *Sender) Send(ctx context.Context, m provider.Message) (provider.Result, error) {
	body, err := json.Marshal(m)
	if err != nil {
		return provider.Result{}, provider.Permanent("encode", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		s.base+"/generic/"+url.PathEscape(string(m.Channel)), bytes.NewReader(body))
	if err != nil {
		return provider.Result{}, provider.Permanent("request", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Notify-Delivery-ID", m.DeliveryID)

	resp, err := s.hc.Do(req)
	if err != nil {
		return provider.Result{}, provider.Retryable("transport", 0, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return provider.Result{}, provider.Retryable("transport", 0, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return provider.Result{}, provider.FromHTTP(resp.StatusCode, resp.Header, b)
	}
	var r response
	if err := json.Unmarshal(b, &r); err != nil || r.ID == "" {
		// Accepted, but no ID to match receipts with: record it as sent.
		return provider.Result{Provider: s.name}, nil //nolint:nilerr // a 2xx is a send, whatever the body
	}
	return provider.Result{Provider: s.name, ProviderMsgID: r.ID}, nil
}
