package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// openLoop schedules requests at fixed intended times (PLAN §19).
type openLoop struct {
	rate        float64       // requests per second
	duration    time.Duration // 0: until ctx is cancelled
	maxInFlight int           // a request due while this many run is dropped
}

// sample is one request's outcome. Latency runs from the intended start, not
// the actual one, so a generator that fell behind still reports the wait.
type sample struct {
	seq      int
	intended time.Time
	latency  time.Duration
	status   int
	err      error
}

// run calls do once per arrival, each in its own goroutine, starting at
// start + seq/rate. It returns when the schedule ends (or ctx is cancelled)
// and every started request has returned. Requests get a context that is not
// cancelled with ctx, so stopping the schedule doesn't fail what is in
// flight; do must bound its own time (the HTTP client's timeout).
func (o openLoop) run(ctx context.Context, do func(ctx context.Context, seq int, intended time.Time) (int, error)) (samples []sample, dropped int) {
	interval := time.Duration(float64(time.Second) / o.rate)
	reqCtx := context.WithoutCancel(ctx)
	sem := make(chan struct{}, o.maxInFlight)
	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	start := time.Now()
	timer := time.NewTimer(0)
	defer timer.Stop()

loop:
	for seq := 0; ; seq++ {
		at := start.Add(time.Duration(seq) * interval)
		if o.duration > 0 && at.Sub(start) >= o.duration {
			break
		}
		if d := time.Until(at); d > 0 {
			timer.Reset(d)
			select {
			case <-ctx.Done():
				break loop
			case <-timer.C:
			}
		} else if ctx.Err() != nil {
			break loop
		}
		select {
		case sem <- struct{}{}:
		default:
			dropped++ // counted, never queued: queueing would hide the overload
			continue
		}
		wg.Go(func() {
			defer func() { <-sem }()
			status, err := do(reqCtx, seq, at)
			s := sample{seq: seq, intended: at, latency: time.Since(at), status: status, err: err}
			mu.Lock()
			samples = append(samples, s)
			mu.Unlock()
		})
	}
	wg.Wait()
	return samples, dropped
}

func runRPS(ctx context.Context, stop context.CancelFunc, args []string) int {
	fs := flag.NewFlagSet("rps", flag.ExitOnError)
	c := commonFlags(fs, "rps")
	rate := fs.Float64("rate", 200, "arrivals per second")
	duration := fs.Duration("duration", time.Minute, "run length (0: until interrupted)")
	maxInFlight := fs.Int("max-inflight", 2000, "concurrent requests before arrivals are dropped")
	kind := fs.String("kind", "booking_confirmed", "template key")
	channels := fs.String("channels", "email", "comma-separated channels (empty: the template's defaults)")
	priority := fs.String("priority", "", "high or bulk (empty: the template category's default)")
	users := fs.Int("users", 1_000_000, "pick recipients from the first N seeded users")
	prefix := fs.String("prefix", "seed_", "seeded user ID prefix (cmd/seed)")
	data := fs.String("data", `{"reservation_id":"R-LOAD","check_in":"2027-01-24","check_out":"2027-01-26",`+
		`"amount_paise":845000,"room_type":"Deluxe Double","hotel_name":"Seaview Residency"}`, "template data (JSON)")
	_ = fs.Parse(args)

	if err := c.validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(*data), &payload); err != nil {
		fmt.Fprintln(os.Stderr, "-data:", err)
		return 2
	}
	if *rate <= 0 || *maxInFlight < 1 || *users < 1 {
		fmt.Fprintln(os.Stderr, "-rate, -max-inflight and -users must be positive")
		return 2
	}

	api := newClient(c.api, c.key, *maxInFlight)
	runID := time.Now().UnixNano()
	chs := splitList(*channels)
	send := func(ctx context.Context, seq int, _ time.Time) (int, error) {
		status, _, err := api.do(ctx, http.MethodPost, "/v1/notifications", sendRequest{
			IdempotencyKey: fmt.Sprintf("lg-%d-%d", runID, seq),
			Kind:           *kind,
			Channels:       chs,
			To:             recipient{UserID: fmt.Sprintf("%s%07d", *prefix, seq%*users)},
			Data:           payload,
			Priority:       *priority,
		})
		return status, err
	}

	fmt.Fprintf(os.Stderr, "rps: %.0f/s for %v against %s\n", *rate, *duration, c.api)
	began := time.Now()
	samples, dropped := openLoop{rate: *rate, duration: *duration, maxInFlight: *maxInFlight}.run(ctx, send)
	stop() // a second interrupt now kills the process
	elapsed := time.Since(began)

	byStatus := map[string]int{}
	var accepted []time.Duration
	rows := make([][]string, 0, len(samples))
	for _, s := range samples {
		key, errText := strconv.Itoa(s.status), ""
		if s.err != nil {
			key, errText = "error", s.err.Error()
		}
		byStatus[key]++
		if s.status == http.StatusAccepted || s.status == http.StatusOK {
			accepted = append(accepted, s.latency)
		}
		rows = append(rows, []string{
			strconv.Itoa(s.seq), strconv.FormatInt(s.intended.UnixMilli(), 10),
			msString(s.latency), strconv.Itoa(s.status), errText,
		})
	}
	sum := rpsSummary{
		Label: c.label, Rate: *rate, Sent: len(samples), Dropped: dropped,
		Achieved: float64(len(samples)) / elapsed.Seconds(), ByStatus: byStatus, Accept: summarize(accepted),
	}
	fmt.Println(sum.Accept.table("accept (2xx)"))
	fmt.Printf("sent %d  dropped %d  achieved %.1f/s  statuses %v\n", sum.Sent, dropped, sum.Achieved, byStatus)

	base := filepath.Join(c.out, c.label)
	if err := writeCSV(base+".csv", []string{"seq", "intended_unix_ms", "latency_ms", "status", "error"}, rows); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := writeJSON(base+".json", sum); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

type rpsSummary struct {
	Label    string         `json:"label"`
	Rate     float64        `json:"rate"`
	Sent     int            `json:"sent"`
	Dropped  int            `json:"dropped"`
	Achieved float64        `json:"achieved_rate"`
	ByStatus map[string]int `json:"by_status"`
	Accept   stats          `json:"accept"`
}
