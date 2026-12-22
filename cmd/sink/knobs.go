package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"
)

// knob is a provider's failure behaviour, applied to every request it gets.
type knob struct {
	LatencyMS   int     `json:"latency_ms"`   // added before answering
	ErrorRate   float64 `json:"error_rate"`   // 0–1: share of requests rejected
	ErrorStatus int     `json:"error_status"` // the rejection's status; 0 means 503
	// DLRDelayMS is how long after accepting an SMS the fake MSG91 and Twilio
	// report it delivered. 0 reports at once, usually before the worker has
	// stored the message ID: the receipt race (PLAN §24.8 E).
	DLRDelayMS int `json:"dlr_delay_ms"`
}

func (k knob) validate() error {
	switch {
	case k.LatencyMS < 0 || k.LatencyMS > 60_000:
		return fmt.Errorf("latency_ms must be 0–60000, got %d", k.LatencyMS)
	case k.ErrorRate < 0 || k.ErrorRate > 1:
		return fmt.Errorf("error_rate must be 0–1, got %v", k.ErrorRate)
	case k.ErrorStatus != 0 && (k.ErrorStatus < 400 || k.ErrorStatus > 599):
		return fmt.Errorf("error_status must be 400–599, got %d", k.ErrorStatus)
	case k.DLRDelayMS < 0 || k.DLRDelayMS > 600_000:
		return fmt.Errorf("dlr_delay_ms must be 0–600000, got %d", k.DLRDelayMS)
	}
	return nil
}

// knobs maps a provider name ("generic", "generic-sms", "smtp", "fcm",
// "msg91", "twilio") to its knob.
type knobs struct {
	mu sync.RWMutex
	m  map[string]knob
}

func newKnobs() *knobs { return &knobs{m: map[string]knob{}} }

func (k *knobs) set(name string, v knob) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.m[name] = v
}

func (k *knobs) get(names ...string) knob {
	k.mu.RLock()
	defer k.mu.RUnlock()
	for _, n := range names {
		if v, ok := k.m[n]; ok {
			return v
		}
	}
	return knob{}
}

// apply waits the knob's latency and decides whether to reject. It returns
// the status to answer with, or 0 to accept.
func (k *knobs) apply(ctx context.Context, names ...string) int {
	v := k.get(names...)
	if v.LatencyMS > 0 {
		t := time.NewTimer(time.Duration(v.LatencyMS) * time.Millisecond)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return http.StatusServiceUnavailable // the client gave up; it won't read this
		case <-t.C:
		}
	}
	if v.ErrorRate > 0 && rand.Float64() < v.ErrorRate { //nolint:gosec // failure injection, not security
		if v.ErrorStatus == 0 {
			return http.StatusServiceUnavailable
		}
		return v.ErrorStatus
	}
	return 0
}

func (k *knobs) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /knobs", func(w http.ResponseWriter, _ *http.Request) {
		k.mu.RLock()
		defer k.mu.RUnlock()
		writeJSON(w, http.StatusOK, k.m)
	})
	// POST /knobs/generic {"latency_ms":50,"error_rate":0.2,"error_status":503}
	// An all-zero body resets the provider to healthy.
	mux.HandleFunc("POST /knobs/{provider}", func(w http.ResponseWriter, r *http.Request) {
		var v knob
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&v); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := v.validate(); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		k.set(r.PathValue("provider"), v)
		writeJSON(w, http.StatusOK, v)
	})
}
