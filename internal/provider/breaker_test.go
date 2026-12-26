package provider

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/zeayush/notification-system-go/internal/platform/clock"
)

// fakeSender answers every send with err, after waiting on gate if set.
type fakeSender struct {
	mu    sync.Mutex
	err   error
	calls atomic.Int32
	gate  chan struct{}
}

func (f *fakeSender) Name() string { return "fake" }

func (f *fakeSender) Send(context.Context, Message) (Result, error) {
	f.calls.Add(1)
	if f.gate != nil {
		<-f.gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return Result{Provider: "fake"}, f.err
}

func (f *fakeSender) set(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

var (
	errFlaky = Retryable("http_503", 0, errors.New("unavailable"))
	errBad   = Permanent("http_400", errors.New("bad request"))
)

var testBreakerCfg = BreakerConfig{
	Window: 30 * time.Second, MinRequests: 20, FailRatio: 0.5, Consecutive: 5, OpenFor: 30 * time.Second,
}

func newBreaker(t *testing.T, cfg BreakerConfig) (Sender, *fakeSender, *clock.Manual, *Metrics) {
	t.Helper()
	f := &fakeSender{}
	clk := clock.NewManual(time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC))
	m := NewMetrics(prometheus.NewRegistry())
	return Chain(f, Breaker(cfg, clk, m)), f, clk, m
}

func state(m *Metrics) State {
	return State(testutil.ToFloat64(m.breakerState.WithLabelValues("fake")))
}

// sendN sends n times, each a second apart unless every is 0.
func sendN(t *testing.T, s Sender, clk *clock.Manual, n int, every time.Duration) {
	t.Helper()
	for range n {
		_, _ = s.Send(t.Context(), Message{})
		clk.Advance(every)
	}
}

func TestBreaker_RatioNeedsMinRequests(t *testing.T) {
	t.Parallel()
	// Alternate ok and fail, so consecutive failures never reach 5.
	s, f, clk, m := newBreaker(t, testBreakerCfg)
	for i := range 19 {
		f.set(nil)
		if i%2 == 1 {
			f.set(errFlaky)
		}
		sendN(t, s, clk, 1, 0)
	}
	if state(m) != StateClosed {
		t.Fatal("tripped below MinRequests")
	}
	f.set(errFlaky)
	sendN(t, s, clk, 1, 0) // 20 calls, 10 failed: ratio 0.5
	if state(m) != StateOpen {
		t.Fatalf("state %s after 10/20 failures", state(m))
	}
}

func TestBreaker_ConsecutiveFailuresTrip(t *testing.T) {
	t.Parallel()
	s, f, clk, m := newBreaker(t, testBreakerCfg)
	f.set(errFlaky)
	sendN(t, s, clk, 4, 0)
	if state(m) != StateClosed {
		t.Fatal("tripped after 4")
	}
	sendN(t, s, clk, 1, 0)
	if state(m) != StateOpen {
		t.Fatal("5 in a row didn't trip it")
	}
}

func TestBreaker_PermanentErrorsNeverTrip(t *testing.T) {
	t.Parallel()
	s, f, clk, m := newBreaker(t, testBreakerCfg)
	f.set(errBad)
	sendN(t, s, clk, 100, 0)
	if state(m) != StateClosed {
		t.Fatal("permanent errors tripped the breaker")
	}
}

func TestBreaker_CancellationIsNeutral(t *testing.T) {
	t.Parallel()
	s, f, clk, m := newBreaker(t, testBreakerCfg)
	f.set(context.Canceled)
	sendN(t, s, clk, 10, 0)
	if state(m) != StateClosed {
		t.Fatal("our own cancellations tripped the breaker")
	}
}

func TestBreaker_OpenRefusesWithoutCalling(t *testing.T) {
	t.Parallel()
	s, f, clk, _ := newBreaker(t, testBreakerCfg)
	f.set(errFlaky)
	sendN(t, s, clk, 5, 0)
	calls := f.calls.Load()

	_, err := s.Send(t.Context(), Message{})
	var open *OpenError
	if !errors.As(err, &open) || open.Remaining != 30*time.Second || open.Provider != "fake" {
		t.Fatalf("err = %v", err)
	}
	clk.Advance(10 * time.Second)
	_, err = s.Send(t.Context(), Message{})
	if !errors.As(err, &open) || open.Remaining != 20*time.Second {
		t.Fatalf("after 10s: %v", err)
	}
	if f.calls.Load() != calls {
		t.Error("an open breaker called the provider")
	}
	if k, after := Classify(err); k != KindRetryable || after != 20*time.Second {
		t.Errorf("classified %s after %v", k, after)
	}
}

func TestBreaker_OneProbeAtATime(t *testing.T) {
	t.Parallel()
	s, f, clk, m := newBreaker(t, testBreakerCfg)
	f.set(errFlaky)
	sendN(t, s, clk, 5, 0)
	clk.Advance(30 * time.Second)

	f.set(nil)
	f.gate = make(chan struct{})
	before := f.calls.Load()
	var (
		wg      sync.WaitGroup
		refused atomic.Int32
	)
	for range 50 {
		wg.Go(func() {
			if _, err := s.Send(context.Background(), Message{}); err != nil {
				refused.Add(1)
			}
		})
	}
	// 49 are refused at once; the probe waits on the gate.
	for refused.Load() < 49 {
		time.Sleep(time.Millisecond)
	}
	if n := f.calls.Load() - before; n != 1 {
		t.Fatalf("%d calls reached the provider while half-open; want 1", n)
	}
	if state(m) != StateHalfOpen {
		t.Errorf("state %s during the probe", state(m))
	}
	close(f.gate)
	wg.Wait()
	if state(m) != StateClosed {
		t.Errorf("state %s after a successful probe", state(m))
	}
}

func TestBreaker_FailedProbeReopens(t *testing.T) {
	t.Parallel()
	s, f, clk, m := newBreaker(t, testBreakerCfg)
	f.set(errFlaky)
	sendN(t, s, clk, 5, 0)
	clk.Advance(30 * time.Second)
	sendN(t, s, clk, 1, 0) // the probe fails
	if state(m) != StateOpen {
		t.Fatalf("state %s", state(m))
	}
	_, err := s.Send(t.Context(), Message{})
	var open *OpenError
	if !errors.As(err, &open) || open.Remaining != 30*time.Second {
		t.Fatalf("a failed probe didn't restart OpenFor: %v", err)
	}
}

func TestBreaker_SuccessfulProbeClearsTheWindow(t *testing.T) {
	t.Parallel()
	cfg := testBreakerCfg
	cfg.Consecutive = 1000        // only the ratio trips it here
	cfg.OpenFor = 5 * time.Second // the old failures are still inside the window
	s, f, clk, m := newBreaker(t, cfg)
	f.set(errFlaky)
	sendN(t, s, clk, 20, 0)
	if state(m) != StateOpen {
		t.Fatal("not open")
	}
	clk.Advance(5 * time.Second)
	f.set(nil)
	sendN(t, s, clk, 1, 0)
	// With the old failures still counted, 18 more would make 38 of 39 and
	// trip it; after a clean reset they are 18 of 19, under MinRequests.
	f.set(errFlaky)
	sendN(t, s, clk, 18, 0)
	if state(m) != StateClosed {
		t.Fatal("old failures survived the probe")
	}
}

func TestBreaker_OldFailuresAgeOut(t *testing.T) {
	t.Parallel()
	cfg := testBreakerCfg
	cfg.Consecutive = 1000
	s, f, clk, m := newBreaker(t, cfg)
	f.set(errFlaky)
	sendN(t, s, clk, 15, 0)
	f.set(nil)
	sendN(t, s, clk, 4, 0) // 19 calls, 15 failed
	clk.Advance(31 * time.Second)
	f.set(errFlaky)
	sendN(t, s, clk, 1, 0) // the earlier 19 are outside the window: 1 call
	if state(m) != StateClosed {
		t.Fatal("failures older than the window were counted")
	}
}
