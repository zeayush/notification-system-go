package httpapi

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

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

// deadLetterAdmin serves the dead-letter list and redrive (PLAN §10
// "Redrive"). Postgres is the dead-letter store: a FAILED row is the letter.
type deadLetterAdmin struct {
	list    DeadLetters
	redrive Redriver
	errs    *errorWriter
}

// deadLetters serves GET /admin/deliveries?status=FAILED&channel=sms
// &since=<RFC 3339>&limit=1..200&before=<next_cursor>, newest failure first.
// FAILED is the only status listed (and the default).
func (a *deadLetterAdmin) deadLetters(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if s := q.Get("status"); s != "" && s != string(domain.StatusFailed) {
		a.errs.write(w, r, &domain.ValidationError{Field: "status", Msg: "only FAILED is listed"})
		return
	}
	var ch domain.Channel
	if s := q.Get("channel"); s != "" {
		ch = domain.Channel(s)
		if !slices.Contains(domain.DeliverableChannels(), ch) {
			a.errs.write(w, r, &domain.ValidationError{Field: "channel", Msg: "unknown channel"})
			return
		}
	}
	var since *time.Time
	if s := q.Get("since"); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			a.errs.write(w, r, &domain.ValidationError{Field: "since", Msg: "want an RFC 3339 time"})
			return
		}
		since = &t
	}
	limit := defaultDeliveriesPage
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxDeliveriesPage {
			a.errs.write(w, r, &domain.ValidationError{Field: "limit", Msg: "must be 1–200"})
			return
		}
		limit = n
	}
	var before *domain.DeliveryCursor
	if s := q.Get("before"); s != "" {
		c, err := decodeCursor(s)
		if err != nil {
			a.errs.write(w, r, err)
			return
		}
		before = c
	}

	views, err := a.list.DeadLetters(r.Context(), ch, since, before, limit)
	if err != nil {
		a.errs.write(w, r, err)
		return
	}
	page := deliveriesPage{Deliveries: make([]deliveryResponse, len(views))}
	for i, v := range views {
		d := toDeliveryResponse(v.Delivery)
		d.NotificationID = v.NotificationID.String()
		d.Provider, d.LastError, d.UpdatedAt = v.Provider, v.LastError, &views[i].UpdatedAt
		page.Deliveries[i] = d
	}
	if len(views) == limit {
		last := views[len(views)-1]
		page.NextCursor = encodeCursor(domain.DeliveryCursor{CreatedAt: last.UpdatedAt, ID: last.ID})
	}
	writeJSON(w, http.StatusOK, page)
}

// retry serves POST /admin/deliveries/{id}/retry: FAILED → PENDING, due now,
// with a redriven event; 409 if the delivery isn't FAILED. The delivery is
// checked again at claim time like any other, so an expired OTP ends EXPIRED
// rather than arriving late.
func (a *deadLetterAdmin) retry(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		a.errs.write(w, r, domain.ErrNotFound)
		return
	}
	if err := a.redrive.Redrive(r.Context(), id); err != nil {
		a.errs.write(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"id": id.String(), "status": string(domain.StatusPending)})
}
