package run

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// start runs Every in a goroutine owned by the test and returns a stop function
// that cancels it and returns its result.
func start(t *testing.T, m *Metrics, fn func(context.Context) error) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Every(ctx, "test", time.Second, discard(), m, fn) }()
	return func() error {
		cancel()
		return <-done
	}
}

func TestEvery_RunsOncePerInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int64
		stop := start(t, NewMetrics(prometheus.NewRegistry()), func(context.Context) error {
			n.Add(1)
			return nil
		})
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if err := stop(); err != nil {
			t.Fatalf("Every returned %v; want nil on cancel", err)
		}
		// The first run is at a jitter in [0, 1s), then once a second.
		if got := n.Load(); got < 10 || got > 11 {
			t.Fatalf("ran %d times in 10 intervals; want 10 or 11", got)
		}
	})
}

func TestEvery_SurvivesErrorsAndPanics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewMetrics(prometheus.NewRegistry())
		var n atomic.Int64
		stop := start(t, m, func(context.Context) error {
			switch n.Add(1) {
			case 1:
				panic("boom")
			case 2:
				return errors.New("transient")
			}
			return nil
		})
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		if got := n.Load(); got < 4 {
			t.Fatalf("loop stopped after a failure: ran %d times", got)
		}
		if got := testutil.ToFloat64(m.errors.WithLabelValues("test")); got != 2 {
			t.Fatalf("notif_loop_errors_total = %v; want 2", got)
		}
	})
}

func TestEvery_CancelDuringJitterReturnsPromptly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int64
		stop := start(t, NewMetrics(prometheus.NewRegistry()), func(context.Context) error {
			n.Add(1)
			return nil
		})
		synctest.Wait() // Every is blocked on its jitter timer
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		if n.Load() > 1 {
			t.Fatalf("ran %d times before the first interval", n.Load())
		}
	})
}

func TestEvery_RejectsNonPositiveInterval(t *testing.T) {
	t.Parallel()
	err := Every(t.Context(), "bad", 0, discard(), NewMetrics(prometheus.NewRegistry()),
		func(context.Context) error { return nil })
	if err == nil {
		t.Fatal("Every(interval=0) = nil; want an error")
	}
}
