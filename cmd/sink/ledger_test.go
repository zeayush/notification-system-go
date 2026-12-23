package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLedgerLookup(t *testing.T) {
	l := newLedger()
	t0 := time.Date(2027, 1, 24, 10, 0, 0, 0, time.UTC)
	now := t0
	l.now = func() time.Time { return now }
	mux := http.NewServeMux()
	l.routes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	l.record("d1")
	now = t0.Add(time.Second)
	l.record("d1") // a duplicate keeps the first time

	res := doHTTP(t, http.MethodGet, srv.URL+"/ledger/d1", "")
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", res.StatusCode)
	}
	var e entry
	if err := json.NewDecoder(res.Body).Decode(&e); err != nil {
		t.Fatal(err)
	}
	if e.Count != 2 || !e.FirstReceivedAt.Equal(t0) {
		t.Fatalf("entry = %+v, want count 2 first %v", e, t0)
	}

	miss := doHTTP(t, http.MethodGet, srv.URL+"/ledger/nope", "")
	defer miss.Body.Close()
	if miss.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown ID: status %d, want 404", miss.StatusCode)
	}

	// The fixed routes still win over {id}.
	sum := doHTTP(t, http.MethodGet, srv.URL+"/ledger/summary", "")
	defer sum.Body.Close()
	var s summary
	if err := json.NewDecoder(sum.Body).Decode(&s); err != nil {
		t.Fatal(err)
	}
	if s != (summary{Received: 2, Unique: 1, Duplicates: 1}) {
		t.Fatalf("summary = %+v", s)
	}
}
