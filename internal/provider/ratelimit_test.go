package provider

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestRateLimit_Paces(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSender{}
		s := Chain(f, RateLimit(10, 1))
		start := time.Now()
		for range 11 {
			if _, err := s.Send(t.Context(), Message{}); err != nil {
				t.Fatal(err)
			}
		}
		// The first send uses the burst; ten more at 10/s take a second.
		if d := time.Since(start); d < 990*time.Millisecond || d > 1010*time.Millisecond {
			t.Errorf("11 sends took %v; want about 1s", d)
		}
	})
}

func TestRateLimit_DeadlineTooSoon(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSender{}
		s := Chain(f, RateLimit(1, 1))
		_, _ = s.Send(t.Context(), Message{}) // takes the burst
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := s.Send(ctx, Message{})
		if k, _ := Classify(err); err == nil || k != KindRetryable {
			t.Fatalf("err = %v (%s)", err, k)
		}
		if time.Since(start) != 0 {
			t.Errorf("waited %v; a deadline before the next token fails at once", time.Since(start))
		}
		if f.calls.Load() != 1 {
			t.Errorf("%d calls; the rejected send must not reach the provider", f.calls.Load())
		}
	})
}
