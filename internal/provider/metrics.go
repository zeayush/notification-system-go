package provider

import "github.com/prometheus/client_golang/prometheus"

// Metrics are the provider middlewares' metrics: breaker state, chaos and
// failover. All are labelled by provider name, a closed set.
type Metrics struct {
	breakerState       *prometheus.GaugeVec
	breakerTransitions *prometheus.CounterVec
	chaos              *prometheus.CounterVec
	failovers          *prometheus.CounterVec
}

// NewMetrics registers the provider metrics with reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		breakerState: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "notif_breaker_state",
			Help: "Circuit breaker state per provider in this process: 0 closed, 1 half-open, 2 open.",
		}, []string{"provider"}),
		breakerTransitions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_breaker_transitions_total",
			Help: "Circuit breaker state changes, by provider and new state.",
		}, []string{"provider", "to"}),
		chaos: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_chaos_injected_total",
			Help: "Sends the chaos middleware failed or delayed on purpose, by provider and kind (error, latency).",
		}, []string{"provider", "kind"}),
		failovers: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_failovers_total",
			Help: "Sends a primary provider failed and a secondary was tried for, by provider pair.",
		}, []string{"from", "to"}),
	}
	reg.MustRegister(m.breakerState, m.breakerTransitions, m.chaos, m.failovers)
	return m
}

// Failover counts one failover from one provider to another.
func (m *Metrics) Failover(from, to string) {
	m.failovers.WithLabelValues(from, to).Inc()
}
