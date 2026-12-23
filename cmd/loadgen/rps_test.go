package main

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// In a synctest bubble time is virtual, so the intended-time arithmetic and
// the latencies are exact.

func TestOpenLoopSchedulesAtIntendedTimes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		samples, dropped := openLoop{rate: 10, duration: time.Second, maxInFlight: 100}.run(t.Context(),
			func(context.Context, int, time.Time) (int, error) {
				time.Sleep(2 * time.Second) // every request is slow
				return http.StatusAccepted, nil
			})
		if dropped != 0 || len(samples) != 10 {
			t.Fatalf("%d samples, %d dropped; want 10, 0", len(samples), dropped)
		}
		slices.SortFunc(samples, func(a, b sample) int { return a.seq - b.seq })
		for i, s := range samples {
			if want := start.Add(time.Duration(i) * 100 * time.Millisecond); !s.intended.Equal(want) {
				t.Errorf("seq %d intended %v, want %v", i, s.intended.Sub(start), want.Sub(start))
			}
			// Slow requests don't push later arrivals back: open loop.
			if s.latency != 2*time.Second {
				t.Errorf("seq %d latency %v, want 2s", i, s.latency)
			}
		}
	})
}

func TestOpenLoopDropsWhenSaturated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		samples, dropped := openLoop{rate: 10, duration: time.Second, maxInFlight: 3}.run(t.Context(),
			func(context.Context, int, time.Time) (int, error) {
				time.Sleep(5 * time.Second)
				return http.StatusAccepted, nil
			})
		if len(samples) != 3 || dropped != 7 {
			t.Fatalf("%d samples, %d dropped; want 3, 7", len(samples), dropped)
		}
	})
}

// A request that starts late (the generator was busy) is charged from its
// intended time: the measurement can't hide the generator's own delay.
func TestOpenLoopMeasuresFromIntendedTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		samples, _ := openLoop{rate: 1, duration: 2 * time.Second, maxInFlight: 10}.run(t.Context(),
			func(_ context.Context, _ int, intended time.Time) (int, error) {
				time.Sleep(300*time.Millisecond - time.Since(intended)) // done 300ms after intended
				return http.StatusAccepted, nil
			})
		for _, s := range samples {
			if s.latency != 300*time.Millisecond {
				t.Fatalf("seq %d latency %v, want 300ms", s.seq, s.latency)
			}
		}
	})
}

func TestOpenLoopStopsOnCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(550*time.Millisecond, cancel)
		samples, _ := openLoop{rate: 10, maxInFlight: 100}.run(ctx, // duration 0: until cancelled
			func(ctx context.Context, _ int, _ time.Time) (int, error) {
				time.Sleep(time.Second)
				return http.StatusAccepted, ctx.Err() // in-flight requests aren't cancelled
			})
		if len(samples) != 6 { // 0, 100, …, 500 ms
			t.Fatalf("%d samples, want 6", len(samples))
		}
		for _, s := range samples {
			if s.err != nil {
				t.Fatalf("seq %d: in-flight request saw %v", s.seq, s.err)
			}
		}
	})
}
