//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zeayush/notification-system-go/pkg/client"
)

var (
	apiURL   string
	sinkURL  string
	adminKey string
	c        *client.Client
	runID    string // makes idempotency keys and user IDs unique per run
	hc       = &http.Client{
		Timeout: 10 * time.Second,
		// Tracking clicks are 302s whose Location the tests check.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" { //nolint:forbidigo // the e2e target comes from the environment, like make's
		return v
	}
	return def
}

func TestMain(m *testing.M) {
	apiURL = strings.TrimRight(env("NOTIFY_API", "http://127.0.0.1:8080"), "/")
	sinkURL = strings.TrimRight(env("NOTIFY_SINK", "http://127.0.0.1:8090"), "/")
	adminKey = env("ADMIN_BOOTSTRAP_KEY", "")
	if adminKey == "" {
		fmt.Fprintln(os.Stderr, "e2e: ADMIN_BOOTSTRAP_KEY is not set (run through make e2e)")
		os.Exit(2)
	}
	if err := waitReady(2 * time.Minute); err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err, "(is the stack up? make bench)")
		os.Exit(2)
	}
	var err error
	c, err = client.New(apiURL, adminKey, client.WithUserAgent("notify-e2e"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		os.Exit(2)
	}
	runID = strconv.FormatInt(time.Now().UnixNano(), 36)
	os.Exit(m.Run())
}

func waitReady(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, apiURL+"/readyz", nil)
		res, err := hc.Do(req)
		if err == nil {
			_ = res.Body.Close()
		}
		cancel()
		if err == nil && res.StatusCode == http.StatusOK {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s/readyz not ready after %v", apiURL, timeout)
		}
		time.Sleep(time.Second)
	}
}

// call sends a raw request (admin endpoints, the sink, tracking URLs: what
// the SDK doesn't cover). url is absolute; body, if not nil, is JSON. It
// returns the status, headers and body.
func call(t *testing.T, method, url string, body any) (int, http.Header, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(url, apiURL+"/v1/") || strings.HasPrefix(url, apiURL+"/admin/") {
		req.Header.Set("Authorization", "Bearer "+adminKey)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := hc.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header, b
}

// mustCall is call that fails the test unless the status is want.
func mustCall(t *testing.T, want int, method, url string, body any) []byte {
	t.Helper()
	status, _, b := call(t, method, url, body)
	if status != want {
		t.Fatalf("%s %s: status %d, want %d: %s", method, url, status, want, b)
	}
	return b
}

// eventually polls cond every 250ms until it reports true or timeout passes.
func eventually(t *testing.T, timeout time.Duration, what string, cond func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		ok, state := cond()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: still %s after %v", what, state, timeout)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// waitDelivery waits until the notification's delivery on channel has one
// of statuses, and returns it.
func waitDelivery(t *testing.T, id, channel string, timeout time.Duration, statuses ...string) client.DeliveryDetail {
	t.Helper()
	var got client.DeliveryDetail
	eventually(t, timeout, id+" "+channel, func() (bool, string) {
		n, err := c.Notification(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range n.Deliveries {
			if d.Channel == channel {
				got = d
				return slices.Contains(statuses, d.Status), d.Status + " " + d.Reason + " " + d.LastError
			}
		}
		return false, "missing"
	})
	return got
}

// sentOrLater are the statuses of a delivery the provider accepted.
var sentOrLater = []string{client.StatusSent, client.StatusDelivered, client.StatusOpened, client.StatusClicked}

func eventTypes(d client.DeliveryDetail) []string {
	out := make([]string, 0, len(d.Events))
	for _, e := range d.Events {
		out = append(out, e.Type)
	}
	return out
}

// knob sets a sink provider's failure knob; t.Cleanup resets it.
func knob(t *testing.T, provider string, v map[string]any) {
	t.Helper()
	mustCall(t, http.StatusOK, http.MethodPost, sinkURL+"/knobs/"+provider, v)
	resetLater(t, sinkURL+"/knobs/"+provider)
}

// chaos sets the API's chaos for a provider (every worker picks it up within
// a second); t.Cleanup turns it off.
func chaos(t *testing.T, provider string, v map[string]any) {
	t.Helper()
	mustCall(t, http.StatusOK, http.MethodPost, apiURL+"/admin/chaos/"+provider, v)
	resetLater(t, apiURL+"/admin/chaos/"+provider)
	time.Sleep(1500 * time.Millisecond) // workers cache chaos settings for a second
}

// resetLater POSTs {} to url when the test ends. Not with t.Context(): that
// is cancelled before cleanups run.
func resetLater(t *testing.T, url string) {
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		if strings.HasPrefix(url, apiURL) {
			req.Header.Set("Authorization", "Bearer "+adminKey)
		}
		if res, err := hc.Do(req); err == nil {
			_ = res.Body.Close()
		}
	})
}

// newUser creates a user unique to this run.
func newUser(t *testing.T, name string, u client.User) string {
	t.Helper()
	id := "e2e_" + name + "_" + runID
	if err := c.UpsertUser(t.Context(), id, u); err != nil {
		t.Fatal(err)
	}
	return id
}
