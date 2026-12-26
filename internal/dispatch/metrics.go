package dispatch

import "github.com/prometheus/client_golang/prometheus"

// Metrics counts accepted sends, replays and deferred enqueues, by priority
// (validated, so the label set is closed: high, bulk).
type Metrics struct {
	accepted *prometheus.CounterVec
	replays  *prometheus.CounterVec
	deferred *prometheus.CounterVec
}

// NewMetrics registers the dispatch metrics with reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		accepted: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_accepted_total",
			Help: "Transactional notifications accepted (202), excluding replays.",
		}, []string{"priority"}),
		replays: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_idempotent_replays_total",
			Help: "Sends answered with the stored response of an earlier request with the same idempotency key.",
		}, []string{"priority"}),
		deferred: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_enqueue_deferred_total",
			Help: "Accepted sends whose queue write failed after commit; the sweeper enqueues them.",
		}, []string{"priority"}),
	}
	reg.MustRegister(m.accepted, m.replays, m.deferred)
	return m
}
