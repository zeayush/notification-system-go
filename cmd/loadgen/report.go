package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"time"
)

// stats are latency percentiles in milliseconds (the blog's charts use ms).
type stats struct {
	N    int     `json:"n"`
	P50  float64 `json:"p50_ms"`
	P90  float64 `json:"p90_ms"`
	P99  float64 `json:"p99_ms"`
	P999 float64 `json:"p999_ms"`
	Max  float64 `json:"max_ms"`
}

// summarize computes nearest-rank percentiles. It doesn't modify lat.
func summarize(lat []time.Duration) stats {
	if len(lat) == 0 {
		return stats{}
	}
	s := slices.Clone(lat)
	slices.Sort(s)
	return stats{
		N:    len(s),
		P50:  ms(percentile(s, 0.50)),
		P90:  ms(percentile(s, 0.90)),
		P99:  ms(percentile(s, 0.99)),
		P999: ms(percentile(s, 0.999)),
		Max:  ms(s[len(s)-1]),
	}
}

// percentile is the nearest-rank percentile of sorted: the smallest value
// with at least q of the samples at or below it. No interpolation: every
// reported number is a latency something actually had.
func percentile(sorted []time.Duration, q float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	// The epsilon keeps 0.999·1000 from rounding up to rank 1000 through
	// floating-point error.
	rank := int(math.Ceil(q*float64(len(sorted)) - 1e-9))
	return sorted[min(max(rank, 1), len(sorted))-1]
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func msString(d time.Duration) string { return strconv.FormatFloat(ms(d), 'f', 3, 64) }

// table renders s as one aligned line.
func (s stats) table(name string) string {
	return fmt.Sprintf("%-14s n=%-7d p50=%8.1fms p90=%8.1fms p99=%8.1fms p99.9=%8.1fms max=%8.1fms",
		name, s.N, s.P50, s.P90, s.P99, s.P999, s.Max)
}

func writeCSV(path string, header []string, rows [][]string) error {
	f, err := os.Create(path) //nolint:gosec // the path comes from the operator's own flags
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	w := csv.NewWriter(f)
	_ = w.Write(header)
	_ = w.WriteAll(rows) // WriteAll flushes
	if err := w.Error(); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", path, err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
