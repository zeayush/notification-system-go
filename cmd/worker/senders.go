package main

import (
	"fmt"
	"net/http"
	"time"

	"github.com/zeayush/notification-system-go/internal/channel/sinksender"
	"github.com/zeayush/notification-system-go/internal/config"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/worker"
)

// providerHTTPClient is shared by the HTTP providers. No overall Timeout: the
// processor bounds every send with SEND_TIMEOUT through its context, and a
// client timeout would cut a send short of that without the worker knowing.
func providerHTTPClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // documented to be *http.Transport
	t.MaxIdleConnsPerHost = 256 // the senders of every pool talk to one host each
	t.IdleConnTimeout = 90 * time.Second
	return &http.Client{Transport: t}
}

// buildSenders returns one fully decorated Sender per channel (PLAN §24.5).
// On Day 4 every channel posts to the sink; Days 5–7 replace one channel each
// with its real client, and Day 7 adds breaker, chaos and rate-limit
// middlewares through provider.Chain.
func buildSenders(cfg config.Config, hc *http.Client) (map[domain.Channel]provider.Sender, error) {
	out := make(map[domain.Channel]provider.Sender)
	for _, ch := range domain.DeliverableChannels() {
		s, err := sinksender.New("sink", cfg.Worker.SinkURL, hc)
		if err != nil {
			return nil, fmt.Errorf("%s sender: %w", ch, err)
		}
		out[ch] = provider.Chain(s)
	}
	return out, nil
}

// buildBuilders returns the message builder per channel: the base mapping
// until tracking (Day 5) adds pixels, links and List-Unsubscribe.
func buildBuilders(clk clock.Clock) map[domain.Channel]worker.Builder {
	out := make(map[domain.Channel]worker.Builder)
	for _, ch := range domain.DeliverableChannels() {
		out[ch] = worker.BaseBuilder{Clock: clk}
	}
	return out
}
