package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultTimeout = 10 * time.Second
	maxResponse    = 1 << 20 // bodies are small; a larger one is cut off, not buffered
	defaultUA      = "notify-go-client/0.1"
)

// Client calls the notification service. It is safe for concurrent use.
type Client struct {
	base    *url.URL
	key     string
	hc      *http.Client
	ua      string
	timeout time.Duration // for the default HTTP client only
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient uses hc for every request: for a custom transport, proxy
// or tracing. Its Timeout (or the request context) bounds each call.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.hc = hc
		}
	}
}

// WithTimeout sets the per-request timeout of the default HTTP client
// (10s). It is ignored with WithHTTPClient: set the timeout on that client.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// WithUserAgent sets the User-Agent, e.g. "hotel-backend/1.4".
func WithUserAgent(ua string) Option {
	return func(c *Client) {
		if ua != "" {
			c.ua = ua
		}
	}
}

// New returns a client for the service at baseURL (e.g.
// "https://notify.example.com") that authenticates with apiKey.
func New(baseURL, apiKey string, opts ...Option) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil {
		return nil, fmt.Errorf("client: base URL: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("client: base URL must be http(s)://host, got %q", baseURL)
	}
	if apiKey == "" {
		return nil, errors.New("client: API key is empty")
	}
	c := &Client{base: u, key: apiKey, ua: defaultUA, timeout: defaultTimeout}
	for _, o := range opts {
		o(c)
	}
	if c.hc == nil {
		c.hc = &http.Client{Timeout: c.timeout}
	}
	return c, nil
}

// Send accepts a notification to one user. The service answers before
// anything is delivered; follow it with Notification(ctx, res.ID).
func (c *Client) Send(ctx context.Context, n Notification) (*SendResponse, error) {
	var out SendResponse
	res, err := c.do(ctx, http.MethodPost, "/v1/notifications", n, &out)
	if err != nil {
		return nil, err
	}
	out.Replayed = res.Header.Get("Idempotent-Replayed") == "true"
	out.Deferred = res.Header.Get("Notification-Queue") == "deferred"
	return &out, nil
}

// Notification returns a notification's timeline.
func (c *Client) Notification(ctx context.Context, id string) (*NotificationDetail, error) {
	var out NotificationDetail
	if _, err := c.do(ctx, http.MethodGet, "/v1/notifications/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateBroadcast accepts a broadcast (admin scope). It returns at once,
// whatever the audience's size; follow it with BroadcastProgress.
func (c *Client) CreateBroadcast(ctx context.Context, b Broadcast) (*BroadcastAccepted, error) {
	var out BroadcastAccepted
	res, err := c.do(ctx, http.MethodPost, "/v1/broadcasts", b, &out)
	if err != nil {
		return nil, err
	}
	out.Replayed = res.Header.Get("Idempotent-Replayed") == "true"
	return &out, nil
}

// BroadcastProgress returns a broadcast's status and delivery counts.
func (c *Client) BroadcastProgress(ctx context.Context, id string) (*BroadcastProgress, error) {
	var out BroadcastProgress
	if _, err := c.do(ctx, http.MethodGet, "/v1/broadcasts/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CancelBroadcast asks a broadcast to stop (admin scope). Deliveries not yet
// sent are cancelled; the broadcast moves to CANCELLING, then CANCELLED.
// Cancelling a finished broadcast is a 409 (permanent).
func (c *Client) CancelBroadcast(ctx context.Context, id string) error {
	_, err := c.do(ctx, http.MethodPost, "/v1/broadcasts/"+url.PathEscape(id)+"/cancel", nil, nil)
	return err
}

// UpsertUser creates or replaces a user.
func (c *Client) UpsertUser(ctx context.Context, id string, u User) error {
	_, err := c.do(ctx, http.MethodPut, "/v1/users/"+url.PathEscape(id), u, nil)
	return err
}

// RegisterDevice adds a push token to a user. Registering a token another
// user has moves it to this one.
func (c *Client) RegisterDevice(ctx context.Context, userID string, d Device) error {
	_, err := c.do(ctx, http.MethodPost, "/v1/users/"+url.PathEscape(userID)+"/devices", d, nil)
	return err
}

// do sends one request. A non-2xx answer is an *APIError; out, if not nil,
// receives a 2xx JSON body. The body is always drained and closed, so the
// connection is reused.
func (c *Client) do(ctx context.Context, method, path string, in, out any) (*http.Response, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("client: encode request: %w", err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base.String()+path, body)
	if err != nil {
		return nil, fmt.Errorf("client: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.ua)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	res, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("client: %s %s: %w", method, path, err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxResponse))
		_ = res.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponse))
	if err != nil {
		return nil, fmt.Errorf("client: %s %s: read response: %w", method, path, err)
	}

	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, apiError(res, raw)
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return nil, fmt.Errorf("client: %s %s: decode response: %w", method, path, err)
		}
	}
	return res, nil
}

// apiError builds the *APIError for a non-2xx response. A body that isn't
// the API's JSON (a proxy's HTML page, say) still gives the status.
func apiError(res *http.Response, raw []byte) *APIError {
	e := &APIError{Status: res.StatusCode, RequestID: res.Header.Get("X-Request-Id")}
	var b errorBody
	if json.Unmarshal(raw, &b) == nil && b.Code != "" {
		e.Code, e.Message = b.Code, b.Message
		if b.RequestID != "" {
			e.RequestID = b.RequestID
		}
	} else {
		e.Message = http.StatusText(res.StatusCode)
	}
	e.RetryAfter = retryAfter(res.Header.Get("Retry-After"), time.Now())
	return e
}

// retryAfter parses Retry-After: delay-seconds or an HTTP date.
func retryAfter(v string, now time.Time) time.Duration {
	if v == "" {
		return 0
	}
	if s, err := strconv.Atoi(v); err == nil && s >= 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}
