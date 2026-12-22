package provider

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/zeayush/notification-system-go/internal/platform/clock"
)

type fakeChaosSource struct {
	mu    sync.Mutex
	s     ChaosSettings
	err   error
	reads int
}

func (f *fakeChaosSource) Chaos(context.Context, string) (ChaosSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.s, f.err
}

func newChaos(src ChaosSource, rnd float64) (Sender, *fakeSender, *clock.Manual) {
	f := &fakeSender{}
	clk := clock.NewManual(time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC))
	mw := Chaos(src, time.Second, clk, func() float64 { return rnd }, slog.New(slog.DiscardHandler), NewMetrics(prometheus.NewRegistry()))
	return Chain(f, mw), f, clk
}

func TestChaos_ErrorRate(t *testing.T) {
	t.Parallel()
	s, f, _ := newChaos(&fakeChaosSource{s: ChaosSettings{ErrorRate: 1}}, 0.99)
	_, err := s.Send(t.Context(), Message{})
	if k, _ := Classify(err); err == nil || k != KindRetryable {
		t.Fatalf("err = %v (%s)", err, k)
	}
	if f.calls.Load() != 0 {
		t.Error("an injected failure called the provider")
	}

	s, f, _ = newChaos(&fakeChaosSource{s: ChaosSettings{ErrorRate: 0.5}}, 0.7)
	if _, err := s.Send(t.Context(), Message{}); err != nil || f.calls.Load() != 1 {
		t.Errorf("draw above the rate: err %v, calls %d", err, f.calls.Load())
	}
}

func TestChaos_NoneByDefault(t *testing.T) {
	t.Parallel()
	s, f, _ := newChaos(&fakeChaosSource{}, 0)
	if _, err := s.Send(t.Context(), Message{}); err != nil || f.calls.Load() != 1 {
		t.Fatalf("err %v, calls %d", err, f.calls.Load())
	}
}

func TestChaos_SourceErrorDisablesIt(t *testing.T) {
	t.Parallel()
	s, f, _ := newChaos(&fakeChaosSource{s: ChaosSettings{ErrorRate: 1}, err: errors.New("redis down")}, 0)
	if _, err := s.Send(t.Context(), Message{}); err != nil || f.calls.Load() != 1 {
		t.Fatalf("err %v, calls %d", err, f.calls.Load())
	}
}

func TestChaos_CachesForTTL(t *testing.T) {
	t.Parallel()
	src := &fakeChaosSource{}
	s, _, clk := newChaos(src, 0)
	for range 10 {
		_, _ = s.Send(t.Context(), Message{})
	}
	clk.Advance(time.Second)
	_, _ = s.Send(t.Context(), Message{})
	if src.reads != 2 {
		t.Errorf("%d reads; want 2 (one per ttl)", src.reads)
	}
}

func TestChaos_LatencyHonoursCancellation(t *testing.T) {
	t.Parallel()
	s, f, _ := newChaos(&fakeChaosSource{s: ChaosSettings{Latency: time.Hour}}, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := s.Send(ctx, Message{})
	if err == nil || time.Since(start) > 5*time.Second || f.calls.Load() != 0 {
		t.Fatalf("err %v after %v, calls %d", err, time.Since(start), f.calls.Load())
	}
}
