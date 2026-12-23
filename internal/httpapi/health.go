package httpapi

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/zeayush/notification-system-go/internal/platform/clock"
)

const (
	// pingTimeout bounds each dependency check, so /readyz answers quickly
	// even when a dependency hangs.
	pingTimeout = 500 * time.Millisecond
	// healthTTL caches the result, so a load balancer polling every 100 ms
	// doesn't turn /readyz into a load test of Postgres and Redis.
	healthTTL = time.Second
)

type readyBody struct {
	Status   string `json:"status"` // ready | degraded | unavailable | draining
	Postgres string `json:"postgres,omitempty"`
	Redis    string `json:"redis,omitempty"`
}

// health pings the dependencies at most once per healthTTL. Callers that
// arrive during a ping wait for its result instead of pinging again.
type health struct {
	pg, redis PingFunc // redis may be nil
	clock     clock.Clock

	mu   sync.Mutex
	at   time.Time
	last readyBody
}

func newHealth(pg, redis PingFunc, c clock.Clock) *health {
	return &health{pg: pg, redis: redis, clock: c}
}

func (h *health) check(ctx context.Context) readyBody {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.clock.Now()
	if !h.at.IsZero() && now.Sub(h.at) < healthTTL {
		return h.last
	}
	// The result is shared, so it must not depend on this caller's context:
	// a client that hangs up mustn't cache "down" for everyone.
	ctx = context.WithoutCancel(ctx)
	body := readyBody{Status: "ready"}
	var wg sync.WaitGroup
	wg.Go(func() { body.Postgres = ping(ctx, h.pg) })
	if h.redis != nil {
		wg.Go(func() { body.Redis = ping(ctx, h.redis) })
	}
	wg.Wait()
	switch {
	case body.Postgres != "ok":
		body.Status = "unavailable"
	case body.Redis == "down":
		body.Status = "degraded"
	}
	h.at, h.last = now, body
	return body
}

func ping(ctx context.Context, fn PingFunc) string {
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := fn(ctx); err != nil {
		return "down"
	}
	return "ok"
}

// healthz reports that the process is alive. Always 200.
func (h *handlers) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// readyz reports whether this replica should receive traffic (PLAN §8 step
// 7, §15):
//
//	draining (shutdown)    503 {"status":"draining"}
//	Postgres unreachable   503 {"status":"unavailable","postgres":"down",…}
//	Redis unreachable      200 {"status":"degraded","postgres":"ok","redis":"down"}
//	both fine              200 {"status":"ready",…}
//
// Redis down is still 200: the API accepts sends without it (the sweeper
// enqueues them later), so the load balancer should keep it in rotation.
func (h *handlers) readyz(w http.ResponseWriter, r *http.Request) {
	if !h.ready() {
		writeJSON(w, http.StatusServiceUnavailable, readyBody{Status: "draining"})
		return
	}
	body := h.health.check(r.Context())
	status := http.StatusOK
	if body.Status == "unavailable" {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, body)
}
