package push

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
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"golang.org/x/sync/errgroup"

	"github.com/zeayush/notification-system-go/internal/config"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/provider"
)

// ProviderName is the push provider's name in metrics and on deliveries.
const ProviderName = "fcm"

const (
	fcmScope = "https://www.googleapis.com/auth/firebase.messaging"
	// maxTTL is FCM's maximum time to live.
	maxTTL = 28 * 24 * time.Hour
	// maxResponse bounds how much of an FCM response is read.
	maxResponse = 64 << 10
)

var (
	errNoContent = errors.New("message has no push content")
	errNoDevices = errors.New("user has no active devices")
)

// Config configures the FCM sender.
type Config struct {
	// Endpoint is config.FCMGoogleEndpoint or the sink's FCM fake.
	Endpoint string
	// ProjectID defaults to the service account's project.
	ProjectID string
	// Credentials is the service-account JSON key. Empty is allowed only
	// against a non-Google endpoint (the sink), with a dummy access token.
	Credentials []byte
	// Concurrency bounds the parallel calls for one delivery's devices.
	Concurrency int
}

// FCM sends one push delivery to every active device of its user (PLAN
// §11.1), one FCM v1 call per device.
//
// A delivery is SENT if at least one device accepted it. Devices that failed
// alongside an accepted one aren't retried: the user got the notification
// somewhere, so "at least once" holds per delivery, not per device. Dead
// tokens are reported in Result.Devices and disabled by the worker's policy.
type FCM struct {
	cfg Config
	hc  *http.Client
	url string // {Endpoint}/v1/projects/{ProjectID}/messages:send
	now func() time.Time

	// newTokens makes an access-token source; tokens is the current one. A
	// 401 replaces it, dropping a cached token the server no longer accepts.
	newTokens func() oauth2.TokenSource
	mu        sync.Mutex
	tokens    oauth2.TokenSource
}

var _ provider.Sender = (*FCM)(nil)

// NewFCM returns an FCM sender. ctx is the process's: token refreshes run
// under it, detached from its cancellation so a draining worker can still
// authenticate its last sends.
//
// hc should allow many idle connections per host and HTTP/2: FCM wants many
// requests multiplexed over few connections.
func NewFCM(ctx context.Context, cfg Config, hc *http.Client) (*FCM, error) {
	endpoint := strings.TrimRight(cfg.Endpoint, "/")
	f := &FCM{cfg: cfg, hc: hc, now: time.Now}
	switch {
	case len(cfg.Credentials) > 0:
		// A service account signs a JWT and exchanges it for an access token
		// that lives an hour; the token source caches and refreshes it.
		jc, err := google.JWTConfigFromJSON(cfg.Credentials, fcmScope)
		if err != nil {
			return nil, fmt.Errorf("fcm: service-account credentials: %w", err)
		}
		if f.cfg.ProjectID == "" {
			var sa struct {
				ProjectID string `json:"project_id"`
			}
			_ = json.Unmarshal(cfg.Credentials, &sa)
			f.cfg.ProjectID = sa.ProjectID
		}
		tctx := context.WithoutCancel(ctx)
		f.newTokens = func() oauth2.TokenSource { return jc.TokenSource(tctx) }
	case endpoint == config.FCMGoogleEndpoint:
		return nil, errors.New("fcm: credentials are required with Google's endpoint")
	default:
		f.newTokens = func() oauth2.TokenSource {
			return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "sink"})
		}
	}
	if f.cfg.ProjectID == "" {
		return nil, errors.New("fcm: no project ID (set FCM_PROJECT_ID)")
	}
	if f.cfg.Concurrency < 1 {
		f.cfg.Concurrency = 1
	}
	f.tokens = f.newTokens()
	f.url = endpoint + "/v1/projects/" + url.PathEscape(f.cfg.ProjectID) + "/messages:send"
	return f, nil
}

// Name implements provider.Sender.
func (f *FCM) Name() string { return ProviderName }

// Send implements provider.Sender. The provider message ID is the first
// accepted device's FCM message name.
//
// With no device accepted: all tokens dead → InvalidAddress (they are still
// disabled, from Result.Devices); any retryable failure → Retryable with the
// longest Retry-After seen; otherwise the first permanent error.
func (f *FCM) Send(ctx context.Context, m provider.Message) (provider.Result, error) {
	if m.Push == nil {
		return provider.Result{}, provider.Permanent("push_no_content", errNoContent)
	}
	if len(m.Push.Devices) == 0 {
		return provider.Result{}, provider.Permanent("push_no_devices", errNoDevices)
	}
	token, err := f.accessToken()
	if err != nil {
		return provider.Result{}, provider.Retryable("fcm_auth", 0, err)
	}

	devices := m.Push.Devices
	results := make([]provider.DeviceResult, len(devices))
	names := make([]string, len(devices))
	var g errgroup.Group
	g.SetLimit(f.cfg.Concurrency)
	for i, d := range devices {
		g.Go(func() error {
			names[i], results[i].Err = f.sendOne(ctx, token, m, d)
			results[i].Token = d.Token
			return nil
		})
	}
	_ = g.Wait() // sendOne reports through results

	return aggregate(results, names)
}

func aggregate(results []provider.DeviceResult, names []string) (provider.Result, error) {
	res := provider.Result{Provider: ProviderName, Devices: results}
	var (
		allInvalid             = true
		firstRetry, firstOther error
		longest                time.Duration
	)
	for i, r := range results {
		if r.Err == nil {
			if res.ProviderMsgID == "" {
				res.ProviderMsgID = names[i]
			}
			continue
		}
		kind, after := provider.Classify(r.Err)
		switch kind {
		case provider.KindInvalidAddress:
		case provider.KindRetryable:
			allInvalid = false
			longest = max(longest, after)
			if firstRetry == nil {
				firstRetry = r.Err
			}
		case provider.KindPermanent:
			allInvalid = false
			if firstOther == nil {
				firstOther = r.Err
			}
		}
	}
	switch {
	case res.ProviderMsgID != "":
		return res, nil
	case allInvalid:
		return res, provider.InvalidAddress("no_valid_device", results[0].Err)
	case firstRetry != nil:
		var pe *provider.Error
		code := "fcm_retry"
		if errors.As(firstRetry, &pe) {
			code = pe.Code
		}
		return res, provider.Retryable(code, longest, firstRetry)
	default:
		return res, firstOther
	}
}

// sendOne sends m to one device and returns the FCM message name.
func (f *FCM) sendOne(ctx context.Context, token string, m provider.Message, d domain.Device) (string, error) {
	body, err := json.Marshal(fcmRequest{Message: f.message(m, d)})
	if err != nil {
		return "", provider.Permanent("fcm_encode", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.url, bytes.NewReader(body))
	if err != nil {
		return "", provider.Permanent("fcm_request", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := f.hc.Do(req)
	if err != nil {
		// Ambiguous: FCM may have accepted it before the connection failed.
		return "", provider.Retryable("fcm_conn", 0, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return "", provider.Retryable("fcm_conn", 0, err)
	}
	if resp.StatusCode != http.StatusOK {
		authExpired, perr := classify(resp.StatusCode, resp.Header, raw)
		if authExpired {
			f.resetTokens()
		}
		return "", perr
	}
	var ok struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(raw, &ok) // accepted either way; the name is for receipts
	return ok.Name, nil
}

func (f *FCM) accessToken() (string, error) {
	f.mu.Lock()
	ts := f.tokens
	f.mu.Unlock()
	t, err := ts.Token()
	if err != nil {
		return "", fmt.Errorf("fcm access token: %w", err)
	}
	return t.AccessToken, nil
}

func (f *FCM) resetTokens() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = f.newTokens()
}

// --- the FCM v1 message ------------------------------------------------------

type fcmRequest struct {
	Message fcmMessage `json:"message"`
}

type fcmMessage struct {
	Token        string            `json:"token"`
	Notification *fcmNotification  `json:"notification,omitempty"`
	Data         map[string]string `json:"data,omitempty"`
	Android      *fcmAndroid       `json:"android,omitempty"`
	Webpush      *fcmWebpush       `json:"webpush,omitempty"`
	APNS         *fcmAPNS          `json:"apns,omitempty"`
}

type fcmNotification struct {
	Title string `json:"title,omitempty"`
	Body  string `json:"body,omitempty"`
}

type fcmAndroid struct {
	Priority string `json:"priority"`
	TTL      string `json:"ttl,omitempty"`
}

type fcmWebpush struct {
	Headers map[string]string `json:"headers"`
}

type fcmAPNS struct {
	Headers map[string]string `json:"headers"`
}

// message builds one device's FCM message.
//
// Web devices get a data-only message, with the title and body in data: the
// service worker (web/demo/firebase-messaging-sw.js) shows the notification
// itself, so it can post the delivered receipt and handle the click. With a
// notification block, the Firebase SDK would show it instead and the page
// would never see the click. Android and iOS get a notification block, which
// the OS shows when the app is in the background.
func (f *FCM) message(m provider.Message, d domain.Device) fcmMessage {
	p := m.Push
	data := make(map[string]string, len(p.Data)+3)
	for k, v := range p.Data {
		data[k] = v
	}
	if p.Link != "" {
		data["link"] = p.Link
	}
	high := m.Priority != domain.PriorityBulk
	ttl := min(p.TTL, maxTTL)

	msg := fcmMessage{Token: d.Token, Data: data}
	switch d.Platform {
	case domain.PlatformWeb:
		data["title"], data["body"] = p.Title, p.Body
		h := map[string]string{"Urgency": pick(high, "high", "normal")}
		if ttl > 0 {
			h["TTL"] = strconv.Itoa(int(ttl / time.Second))
		}
		msg.Webpush = &fcmWebpush{Headers: h}
	case domain.PlatformAndroid:
		msg.Notification = &fcmNotification{Title: p.Title, Body: p.Body}
		msg.Android = &fcmAndroid{Priority: pick(high, "HIGH", "NORMAL")}
		if ttl > 0 {
			msg.Android.TTL = strconv.Itoa(int(ttl/time.Second)) + "s"
		}
	case domain.PlatformIOS:
		msg.Notification = &fcmNotification{Title: p.Title, Body: p.Body}
		h := map[string]string{"apns-priority": pick(high, "10", "5")}
		if ttl > 0 {
			h["apns-expiration"] = strconv.FormatInt(f.now().Add(ttl).Unix(), 10)
		}
		msg.APNS = &fcmAPNS{Headers: h}
	}
	return msg
}

func pick(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}
