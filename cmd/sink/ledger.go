package main

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"sync"
)

// ledger counts, per delivery ID, the messages the sink ACCEPTED: requests it
// answered with success. A request rejected through a knob was not delivered,
// and counting it would hide lost messages. The benchmarks' "0 lost, N
// duplicates" claim rests on this rule.
type ledger struct {
	mu       sync.Mutex
	counts   map[string]int
	received int
}

func newLedger() *ledger { return &ledger{counts: map[string]int{}} }

func (l *ledger) record(deliveryID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.counts[deliveryID]++
	l.received++
}

type summary struct {
	Received   int `json:"received"`   // accepted requests
	Unique     int `json:"unique"`     // distinct delivery IDs
	Duplicates int `json:"duplicates"` // received - unique: extra copies of a delivery
}

func (l *ledger) summary() summary {
	l.mu.Lock()
	defer l.mu.Unlock()
	return summary{Received: l.received, Unique: len(l.counts), Duplicates: l.received - len(l.counts)}
}

func (l *ledger) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /ledger/summary", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, l.summary())
	})
	// CSV delivery_id,count, sorted, for joining against the deliveries table.
	mux.HandleFunc("GET /ledger/export", func(w http.ResponseWriter, _ *http.Request) {
		l.mu.Lock()
		ids := make([]string, 0, len(l.counts))
		for id := range l.counts {
			ids = append(ids, id)
		}
		counts := make(map[string]int, len(l.counts))
		for id, n := range l.counts {
			counts[id] = n
		}
		l.mu.Unlock()
		slices.Sort(ids)

		w.Header().Set("Content-Type", "text/csv")
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"delivery_id", "count"})
		for _, id := range ids {
			_ = cw.Write([]string{id, strconv.Itoa(counts[id])})
		}
		cw.Flush()
	})
	mux.HandleFunc("POST /ledger/reset", func(w http.ResponseWriter, _ *http.Request) {
		l.mu.Lock()
		l.counts, l.received = map[string]int{}, 0
		l.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
