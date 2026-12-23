// Command loadgen drives the API with transactional load and measures OTP
// latency (PLAN §19).
//
//	loadgen rps       [-rate 200] [-duration 60s] [-max-inflight 2000] [-users 1000000] ...
//	loadgen otp-probe [-every 200ms] [-duration 0] [-sink http://localhost:8090] ...
//
// Both are open loop: requests start at fixed intended times whatever the
// server is doing, and latency is measured from the intended time. A closed
// loop (send the next request when the previous returns) slows down exactly
// when the server does and hides the slow moments: coordinated omission
// (Gil Tene, "How NOT to Measure Latency"). When too many requests are in
// flight the next one is dropped and counted, never queued.
//
// Each run writes <out>/<label>.csv (one row per request) and
// <out>/<label>.json (the percentiles), for the blog's charts and for the
// demo scripts' pass conditions.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() { os.Exit(run(os.Args[1:])) }

const usage = `usage: loadgen rps|otp-probe [flags]  (loadgen <command> -h for flags)`

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	switch args[0] {
	case "rps":
		return runRPS(ctx, stop, args[1:])
	case "otp-probe":
		return runProbe(ctx, stop, args[1:])
	default:
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
}

// common holds the flags both commands take.
type common struct {
	api   string
	key   string
	out   string
	label string
}

func commonFlags(fs *flag.FlagSet, label string) *common {
	c := &common{}
	fs.StringVar(&c.api, "api", "http://localhost:8080", "API base URL")
	fs.StringVar(&c.key, "key", "", "API key with the send scope (required)")
	fs.StringVar(&c.out, "out", "loadgen-out", "directory for the CSV and JSON results")
	fs.StringVar(&c.label, "label", label, "result file name, e.g. idle or during")
	return c
}

func (c *common) validate() error {
	if c.key == "" {
		return fmt.Errorf("-key is required")
	}
	if !strings.HasPrefix(c.api, "http://") && !strings.HasPrefix(c.api, "https://") {
		return fmt.Errorf("-api must be an http(s) URL, got %q", c.api)
	}
	return os.MkdirAll(c.out, 0o750)
}

// client is a minimal API client. It doesn't use pkg/client on purpose: the
// load generator measures the wire, and must keep working while the SDK
// changes.
type client struct {
	base string
	key  string
	hc   *http.Client
}

// newClient keeps up to maxConns idle connections per host. The default
// (2) would open and close a connection for most requests at a few hundred
// a second, and the generator would measure TCP setup and run out of
// ephemeral ports.
func newClient(base, key string, maxConns int) *client {
	tr := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // always *http.Transport
	tr.MaxIdleConns = maxConns
	tr.MaxIdleConnsPerHost = maxConns
	return &client{base: strings.TrimRight(base, "/"), key: key, hc: &http.Client{Transport: tr, Timeout: 30 * time.Second}}
}

// do sends a JSON request and returns the status and at most 1 MB of body.
func (c *client) do(ctx context.Context, method, path string, in any) (int, []byte, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, nil, fmt.Errorf("marshal: %w", err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return 0, nil, fmt.Errorf("request: %w", err)
	}
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	_, _ = io.Copy(io.Discard, res.Body) // drain, so the connection is reused
	if err != nil {
		return res.StatusCode, nil, fmt.Errorf("%s %s: read body: %w", method, path, err)
	}
	return res.StatusCode, b, nil
}

// sendRequest is the body of POST /v1/notifications (a copy of the API's
// DTO, like pkg/client's).
type sendRequest struct {
	IdempotencyKey string         `json:"idempotency_key"`
	Kind           string         `json:"kind"`
	Channels       []string       `json:"channels,omitempty"`
	To             recipient      `json:"to"`
	Data           map[string]any `json:"data,omitempty"`
	Priority       string         `json:"priority,omitempty"`
}

type recipient struct {
	UserID string `json:"user_id"`
	Phone  string `json:"phone,omitempty"`
}

type acceptedResponse struct {
	ID         string `json:"id"`
	Deliveries []struct {
		Channel string `json:"channel"`
		ID      string `json:"id"`
		Status  string `json:"status"`
	} `json:"deliveries"`
}

func splitList(s string) []string {
	var out []string
	for f := range strings.SplitSeq(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}
