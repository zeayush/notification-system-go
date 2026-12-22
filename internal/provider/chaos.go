package provider

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/zeayush/notification-system-go/internal/platform/clock"
)

// ChaosSettings are the failures injected into one provider's sends.
type ChaosSettings struct {
	ErrorRate float64       // 0–1: share of sends failed without calling the provider
	Latency   time.Duration // added before every send
}

// Active reports whether the settings inject anything.
func (s ChaosSettings) Active() bool { return s.ErrorRate > 0 || s.Latency > 0 }

// ChaosSource returns a provider's current chaos settings (*queue.Queue,
// shared by every worker through Redis).
type ChaosSource interface {
	Chaos(ctx context.Context, provider string) (ChaosSettings, error)
}

var errChaos = errors.New("injected by chaos")

// chaosLogEvery bounds how often an unreadable source is logged.
const chaosLogEvery = time.Minute

// Chaos injects latency and retryable errors into a provider's sends, from
// settings an admin changes at run time (POST /admin/chaos/{provider}, PLAN
// §11.3). Settings are cached for ttl, so a send costs a Redis read at most
// once per ttl.
//
// A source error disables chaos: chaos must never be the reason sends fail
// when Redis is down.
func Chaos(src ChaosSource, ttl time.Duration, c clock.Clock, rnd func() float64, log *slog.Logger, m *Metrics) Middleware {
	return func(next Sender) Sender {
		return &chaos{next: next, src: src, ttl: ttl, clock: c, rnd: rnd, log: log, m: m}
	}
}

type chaos struct {
	next  Sender
	src   ChaosSource
	ttl   time.Duration
	clock clock.Clock
	rnd   func() float64
	log   *slog.Logger
	m     *Metrics

	mu       sync.Mutex
	cached   ChaosSettings
	expires  time.Time
	loggedAt time.Time
}

func (c *chaos) Name() string { return c.next.Name() }

func (c *chaos) Send(ctx context.Context, m Message) (Result, error) {
	s := c.settings(ctx)
	name := c.next.Name()
	if s.Latency > 0 {
		c.m.chaos.WithLabelValues(name, "latency").Inc()
		t := time.NewTimer(s.Latency)
		select {
		case <-ctx.Done():
			t.Stop()
			return Result{Provider: name}, Retryable("chaos_latency", 0, ctx.Err())
		case <-t.C:
		}
	}
	if s.ErrorRate > 0 && c.rnd() < s.ErrorRate {
		c.m.chaos.WithLabelValues(name, "error").Inc()
		return Result{Provider: name}, Retryable("chaos", 0, errChaos)
	}
	return c.next.Send(ctx, m)
}

// settings returns the cached settings, refreshing them once per ttl. The
// lock is held across the read so concurrent sends don't all hit Redis when
// the cache expires; the read is one HGETALL.
func (c *chaos) settings(ctx context.Context) ChaosSettings {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock.Now()
	if now.Before(c.expires) {
		return c.cached
	}
	s, err := c.src.Chaos(ctx, c.next.Name())
	if err != nil {
		if now.Sub(c.loggedAt) >= chaosLogEvery {
			c.loggedAt = now
			c.log.WarnContext(ctx, "chaos settings unreadable; chaos disabled",
				slog.String("provider", c.next.Name()), slog.String("err", err.Error()))
		}
		s = ChaosSettings{}
	}
	c.cached, c.expires = s, now.Add(c.ttl)
	return s
}
