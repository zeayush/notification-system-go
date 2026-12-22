package httpapi

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/provider"
)

// maxChaosLatency bounds injected latency; SEND_TIMEOUT cuts sends off long
// before it anyway.
const maxChaosLatency = 60 * time.Second

// chaosAdmin serves the chaos switch (PLAN §11.3): failures injected into a
// provider's sends across every worker, for the failover and breaker demos.
type chaosAdmin struct {
	chaos     ChaosAdmin
	providers []string
	errs      *errorWriter
}

// chaosBody is the request and response of the chaos routes.
type chaosBody struct {
	ErrorRate float64 `json:"error_rate"`
	LatencyMS int     `json:"latency_ms"`
}

func toChaosBody(s provider.ChaosSettings) chaosBody {
	return chaosBody{ErrorRate: s.ErrorRate, LatencyMS: int(s.Latency / time.Millisecond)}
}

// list serves GET /admin/chaos: the settings of every configured provider.
func (c *chaosAdmin) list(w http.ResponseWriter, r *http.Request) {
	all, err := c.chaos.AllChaos(r.Context(), c.providers)
	if err != nil {
		c.errs.write(w, r, fmt.Errorf("%w: %w", domain.ErrUnavailable, err))
		return
	}
	out := make(map[string]chaosBody, len(all))
	for p, s := range all {
		out[p] = toChaosBody(s)
	}
	writeJSON(w, http.StatusOK, out)
}

// set serves POST /admin/chaos/{provider} {"error_rate":1,"latency_ms":0}.
// All zeros turns chaos off. Workers pick it up within a second.
func (c *chaosAdmin) set(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("provider")
	if !slices.Contains(c.providers, name) {
		c.errs.write(w, r, domain.ErrNotFound)
		return
	}
	var req chaosBody
	if err := decodeStrict(r, &req); err != nil {
		c.errs.write(w, r, err)
		return
	}
	s := provider.ChaosSettings{ErrorRate: req.ErrorRate, Latency: time.Duration(req.LatencyMS) * time.Millisecond}
	switch {
	case req.ErrorRate < 0 || req.ErrorRate > 1:
		c.errs.write(w, r, &domain.ValidationError{Field: "error_rate", Msg: "want 0–1"})
		return
	case s.Latency < 0 || s.Latency > maxChaosLatency:
		c.errs.write(w, r, &domain.ValidationError{Field: "latency_ms", Msg: "want 0–60000"})
		return
	}
	if err := c.chaos.SetChaos(r.Context(), name, s); err != nil {
		c.errs.write(w, r, fmt.Errorf("%w: %w", domain.ErrUnavailable, err))
		return
	}
	writeJSON(w, http.StatusOK, toChaosBody(s))
}
