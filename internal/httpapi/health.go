package httpapi

import (
	"context"
	"net/http"
	"time"
)

// pingTimeout bounds each dependency check, so /readyz answers quickly even when
// a dependency hangs.
const pingTimeout = 500 * time.Millisecond

type readyBody struct {
	Status   string `json:"status"` // ready | degraded | unavailable | draining
	Postgres string `json:"postgres,omitempty"`
	Redis    string `json:"redis,omitempty"`
}

// healthz reports that the process is alive. Always 200.
func (h *handlers) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// readyz reports whether this replica should receive traffic. Postgres is
// required. Redis is not: without it the API still accepts sends (the sweeper
// enqueues them later, PLAN §8 step 7), so Redis down is "degraded" with 200.
// While draining for shutdown it is 503, so the load balancer moves away first.
// Day 8 adds caching of the ping results.
func (h *handlers) readyz(w http.ResponseWriter, r *http.Request) {
	if !h.ready() {
		writeJSON(w, http.StatusServiceUnavailable, readyBody{Status: "draining"})
		return
	}
	body := readyBody{Status: "ready", Postgres: check(r.Context(), h.pingPG)}
	if h.pingRedis != nil {
		body.Redis = check(r.Context(), h.pingRedis)
	}
	status := http.StatusOK
	switch {
	case body.Postgres != "ok":
		body.Status, status = "unavailable", http.StatusServiceUnavailable
	case body.Redis == "down":
		body.Status = "degraded"
	}
	writeJSON(w, status, body)
}

func check(ctx context.Context, ping PingFunc) string {
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := ping(ctx); err != nil {
		return "down"
	}
	return "ok"
}
