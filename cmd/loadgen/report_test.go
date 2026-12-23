package main

import (
	"math/rand/v2"
	"testing"
	"time"
)

func TestSummarizeKnownDistribution(t *testing.T) {
	t.Parallel()
	lat := make([]time.Duration, 1000)
	for i := range lat {
		lat[i] = time.Duration(i+1) * time.Millisecond // 1..1000 ms
	}
	rand.Shuffle(len(lat), func(i, j int) { lat[i], lat[j] = lat[j], lat[i] })
	first := lat[0]

	got := summarize(lat)
	want := stats{N: 1000, P50: 500, P90: 900, P99: 990, P999: 999, Max: 1000}
	if got != want {
		t.Fatalf("summarize = %+v, want %+v", got, want)
	}
	if lat[0] != first {
		t.Fatal("summarize sorted its input")
	}
}

func TestPercentileEdges(t *testing.T) {
	t.Parallel()
	if s := summarize(nil); s != (stats{}) {
		t.Fatalf("empty: %+v", s)
	}
	one := summarize([]time.Duration{7 * time.Millisecond})
	if one.P50 != 7 || one.P999 != 7 || one.Max != 7 {
		t.Fatalf("one sample: %+v", one)
	}
	// Two samples: p50 is the lower one (nearest rank 1), p90 the upper.
	two := []time.Duration{time.Millisecond, 2 * time.Millisecond}
	if p := percentile(two, 0.5); p != time.Millisecond {
		t.Fatalf("p50 of [1 2] = %v", p)
	}
	if p := percentile(two, 0.9); p != 2*time.Millisecond {
		t.Fatalf("p90 of [1 2] = %v", p)
	}
}
