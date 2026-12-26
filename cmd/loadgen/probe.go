package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// probe is one OTP the probe sent.
type probe struct {
	seq        int
	intended   time.Time
	accept     time.Duration // intended start → the API's answer
	status     int
	deliveryID string        // of the probe channel; "" if not accepted
	e2e        time.Duration // intended start → first received by the sink
	received   bool
}

// runProbe sends one high-priority message every -every to a dedicated user
// and measures two latencies: accept (the API's answer) and end to end (the
// sink's first-received time for the delivery, from GET /ledger/{id}). End
// to end is what an OTP user waits for: API + queue + worker + provider.
// The sink and the probe must share a clock (one machine).
//
// Run it at idle and during a 1M broadcast, with -label idle / during, and
// compare (PLAN §19): the broadcast must not slow it down much, because high
// priority has its own streams and pools. -channel must be one the broadcast
// uses too, or the comparison proves nothing: the default broadcast is
// email + push, so the probe defaults to email.
func runProbe(ctx context.Context, stop context.CancelFunc, args []string) int {
	fs := flag.NewFlagSet("otp-probe", flag.ExitOnError)
	c := commonFlags(fs, "probe")
	every := fs.Duration("every", 200*time.Millisecond, "interval between probes")
	duration := fs.Duration("duration", 0, "run length (0: until interrupted)")
	sink := fs.String("sink", "http://localhost:8090", "sink base URL (its ledger has the receive times)")
	settle := fs.Duration("settle", 30*time.Second, "after the last probe, how long deliveries may take to arrive")
	user := fs.String("user", "otp_probe", "probe user ID (created or updated at start)")
	channel := fs.String("channel", "email", "channel to probe (one the broadcast uses)")
	kind := fs.String("kind", "hold_expiring", "template key with a source for -channel")
	_ = fs.Parse(args)

	if err := c.validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *every <= 0 {
		fmt.Fprintln(os.Stderr, "-every must be positive")
		return 2
	}
	api := newClient(c.api, c.key, 64)
	sinkAPI := newClient(*sink, "", 8)

	status, body, err := api.do(ctx, http.MethodPut, "/v1/users/"+url.PathEscape(*user), map[string]string{
		"name": "OTP probe", "email": "otp-probe@example.com", "phone": "+919999900001",
	})
	if err != nil || status != http.StatusOK {
		fmt.Fprintf(os.Stderr, "create probe user: status %d %s %v\n", status, body, err)
		return 1
	}

	var (
		mu     sync.Mutex
		probes []probe
	)
	runID := time.Now().UnixNano()
	send := func(ctx context.Context, seq int, intended time.Time) (int, error) {
		status, body, err := api.do(ctx, http.MethodPost, "/v1/notifications", sendRequest{
			IdempotencyKey: fmt.Sprintf("probe-%d-%d", runID, seq),
			Kind:           *kind,
			Channels:       []string{*channel},
			To:             recipient{UserID: *user},
			Data: map[string]any{
				"reservation_id":  fmt.Sprintf("P-%d", seq),
				"pay_link":        "https://hotel.example/pay/P",
				"hold_expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			},
			Priority: "high",
		})
		p := probe{seq: seq, intended: intended, accept: time.Since(intended), status: status}
		if err == nil && status == http.StatusAccepted {
			var a acceptedResponse
			if json.Unmarshal(body, &a) == nil {
				for _, d := range a.Deliveries {
					if d.Channel == *channel && d.Status == "PENDING" {
						p.deliveryID = d.ID
					}
				}
			}
		}
		mu.Lock()
		probes = append(probes, p)
		mu.Unlock()
		return status, err
	}

	fmt.Fprintf(os.Stderr, "otp-probe: every %v over %s to %s (%s)\n", *every, *channel, *user, c.label)
	_, dropped := openLoop{rate: float64(time.Second) / float64(*every), duration: *duration, maxInFlight: 256}.run(ctx, send)
	stop() // a second interrupt now kills the process

	fmt.Fprintf(os.Stderr, "otp-probe: %d sent, waiting %v for deliveries\n", len(probes), *settle)
	lookup := context.WithoutCancel(ctx) // the interrupt that ended the run mustn't end the lookups
	deadline := time.Now().Add(*settle)
	for i := range probes {
		p := &probes[i]
		if p.deliveryID == "" {
			continue
		}
		for {
			first, ok, err := firstReceived(lookup, sinkAPI, p.deliveryID)
			if err != nil {
				fmt.Fprintln(os.Stderr, "sink ledger:", err)
				return 1
			}
			if ok {
				p.e2e, p.received = first.Sub(p.intended), true
				break
			}
			if time.Now().After(deadline) {
				break // counted missing
			}
			time.Sleep(200 * time.Millisecond)
		}
	}

	sum := probeSummary{Label: c.label, Sent: len(probes), Dropped: dropped}
	var accepts, e2es []time.Duration
	rows := make([][]string, 0, len(probes))
	for _, p := range probes {
		e2e := ""
		switch {
		case p.deliveryID == "":
			sum.Rejected++
		case p.received:
			e2es = append(e2es, p.e2e)
			e2e = msString(p.e2e)
		default:
			sum.Missing++
		}
		if p.deliveryID != "" {
			accepts = append(accepts, p.accept)
		}
		rows = append(rows, []string{
			strconv.Itoa(p.seq), strconv.FormatInt(p.intended.UnixMilli(), 10),
			msString(p.accept), strconv.Itoa(p.status), p.deliveryID, e2e,
		})
	}
	sum.Accept, sum.E2E = summarize(accepts), summarize(e2es)
	fmt.Println(sum.Accept.table("accept"))
	fmt.Println(sum.E2E.table("end to end"))
	fmt.Printf("sent %d  rejected %d  missing %d  dropped %d\n", sum.Sent, sum.Rejected, sum.Missing, sum.Dropped)

	base := filepath.Join(c.out, c.label)
	if err := writeCSV(base+".csv",
		[]string{"seq", "intended_unix_ms", "accept_ms", "status", "delivery_id", "e2e_ms"}, rows); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := writeJSON(base+".json", sum); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if sum.Missing > 0 || sum.Rejected > 0 {
		return 1
	}
	return 0
}

type probeSummary struct {
	Label    string `json:"label"`
	Sent     int    `json:"sent"`
	Rejected int    `json:"rejected"` // not 202 with a PENDING delivery on the channel
	Missing  int    `json:"missing"`  // accepted, never reached the sink within -settle
	Dropped  int    `json:"dropped"`
	Accept   stats  `json:"accept"`
	E2E      stats  `json:"e2e"`
}

// firstReceived asks the sink when it first accepted deliveryID.
func firstReceived(ctx context.Context, sink *client, deliveryID string) (time.Time, bool, error) {
	status, body, err := sink.do(ctx, http.MethodGet, "/ledger/"+url.PathEscape(deliveryID), nil)
	switch {
	case err != nil:
		return time.Time{}, false, err
	case status == http.StatusNotFound:
		return time.Time{}, false, nil
	case status != http.StatusOK:
		return time.Time{}, false, fmt.Errorf("GET /ledger/%s: status %d", deliveryID, status)
	}
	var e struct {
		FirstReceivedAt time.Time `json:"first_received_at"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		return time.Time{}, false, fmt.Errorf("decode ledger entry: %w", err)
	}
	return e.FirstReceivedAt, true, nil
}
