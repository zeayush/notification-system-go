package provider

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/zeayush/notification-system-go/internal/platform/clock"
)

// BreakerConfig is a circuit breaker's thresholds (config.BreakerConfig).
type BreakerConfig struct {
	Window      time.Duration // the failure ratio's look-back, in whole seconds
	MinRequests int           // calls in Window before the ratio counts
	FailRatio   float64       // failed/total in Window that trips it
	Consecutive int           // failures in a row that trip it regardless
	OpenFor     time.Duration // how long it stays open before one probe
}

// State is a breaker's state. The values are the notif_breaker_state gauge.
type State int8

// States.
const (
	StateClosed State = iota
	StateHalfOpen
	StateOpen
)

// String implements fmt.Stringer.
func (s State) String() string {
	switch s {
	case StateClosed:
		return "closed"
	case StateHalfOpen:
		return "half_open"
	case StateOpen:
		return "open"
	}
	return "unknown"
}

// probeBusyWait is the OpenError delay for callers turned away while a
// half-open probe is in flight: the probe will have answered by then.
const probeBusyWait = time.Second

// Breaker stops calling a failing provider and probes it before trusting it
// again (PLAN §11.3, §24.5). Its state is per process: replicas trip
// independently.
//
// Only retryable failures count against the provider. A Permanent or
// InvalidAddress error means it answered and judged the request; counting
// those would let a batch of bad numbers open the breaker on a healthy
// provider. A send cancelled by our own shutdown counts as nothing.
//
// While open, Send returns an *OpenError at once, without calling the
// provider: the retry policy waits out Remaining, and a failover moves to its
// secondary in microseconds.
func Breaker(cfg BreakerConfig, c clock.Clock, m *Metrics) Middleware {
	return func(next Sender) Sender {
		b := &breaker{
			next:    next,
			cfg:     cfg,
			clock:   c,
			m:       m,
			buckets: make([]bucket, max(1, int(cfg.Window/time.Second))),
		}
		m.breakerState.WithLabelValues(next.Name()).Set(float64(StateClosed))
		return b
	}
}

type breaker struct {
	next  Sender
	cfg   BreakerConfig
	clock clock.Clock
	m     *Metrics

	mu            sync.Mutex // guards everything below; never held across next.Send
	state         State
	buckets       []bucket // a ring of one-second buckets, indexed by unix second
	consecutive   int
	openedAt      time.Time
	probeInFlight bool
}

type bucket struct {
	sec      int64
	ok, fail int
}

// outcome is how a send counts.
type outcome int8

const (
	neutral outcome = iota // counts as nothing (our own cancellation)
	success                // the provider answered
	failure                // retryable: the provider is struggling
)

func (b *breaker) Name() string { return b.next.Name() }

func (b *breaker) Send(ctx context.Context, m Message) (Result, error) {
	probe, err := b.allow()
	if err != nil {
		return Result{Provider: b.next.Name()}, err
	}
	res, sendErr := b.next.Send(ctx, m)
	b.record(probe, classifyOutcome(sendErr))
	return res, sendErr
}

func classifyOutcome(err error) outcome {
	switch {
	case err == nil:
		return success
	case errors.Is(err, context.Canceled):
		return neutral
	}
	if k, _ := Classify(err); k == KindRetryable {
		return failure
	}
	return success
}

// allow decides whether a send may go out; probe reports that it is the one
// half-open probe.
func (b *breaker) allow() (probe bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case StateClosed:
		return false, nil
	case StateOpen:
		elapsed := b.clock.Now().Sub(b.openedAt)
		if elapsed < b.cfg.OpenFor {
			return false, &OpenError{Provider: b.next.Name(), Remaining: b.cfg.OpenFor - elapsed}
		}
		b.setState(StateHalfOpen)
		b.probeInFlight = true
		return true, nil
	case StateHalfOpen:
		if b.probeInFlight {
			return false, &OpenError{Provider: b.next.Name(), Remaining: probeBusyWait}
		}
		// The last probe was neutral (cancelled): this call probes instead.
		b.probeInFlight = true
		return true, nil
	}
	return false, nil
}

func (b *breaker) record(probe bool, o outcome) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock.Now()

	if probe {
		b.probeInFlight = false
		switch o {
		case success:
			b.setState(StateClosed)
			clear(b.buckets)
			b.consecutive = 0
		case failure:
			b.trip(now)
		case neutral:
		}
		return
	}
	// A send that started while closed and ended after a trip, or any
	// neutral outcome, changes nothing.
	if b.state != StateClosed || o == neutral {
		return
	}
	bk := b.bucket(now)
	if o == success {
		bk.ok++
		b.consecutive = 0
		return
	}
	bk.fail++
	b.consecutive++
	ok, fail := b.totals(now)
	total := ok + fail
	if b.consecutive >= b.cfg.Consecutive ||
		(total >= b.cfg.MinRequests && float64(fail)/float64(total) >= b.cfg.FailRatio) {
		b.trip(now)
	}
}

func (b *breaker) trip(now time.Time) {
	b.setState(StateOpen)
	b.openedAt = now
	b.consecutive = 0
}

// bucket returns now's bucket, reusing a ring slot left from an older second.
func (b *breaker) bucket(now time.Time) *bucket {
	sec := now.Unix()
	bk := &b.buckets[int(sec%int64(len(b.buckets)))]
	if bk.sec != sec {
		*bk = bucket{sec: sec}
	}
	return bk
}

// totals sums the buckets inside the window. A slot from an older second is
// stale, not zero: it must be skipped, not added.
func (b *breaker) totals(now time.Time) (ok, fail int) {
	sec := now.Unix()
	n := int64(len(b.buckets))
	for _, bk := range b.buckets {
		if age := sec - bk.sec; age >= 0 && age < n {
			ok += bk.ok
			fail += bk.fail
		}
	}
	return ok, fail
}

func (b *breaker) setState(s State) {
	if s == b.state {
		return
	}
	b.state = s
	name := b.next.Name()
	b.m.breakerState.WithLabelValues(name).Set(float64(s))
	b.m.breakerTransitions.WithLabelValues(name, s.String()).Inc()
}
