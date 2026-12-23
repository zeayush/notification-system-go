package sms

import "github.com/prometheus/client_golang/prometheus"

// Metrics are the SMS channel's own metrics.
type Metrics struct {
	segments *prometheus.CounterVec
}

// NewMetrics registers the SMS metrics with reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		segments: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_sms_segments_total",
			Help: "SMS segments built, by encoding: the billing unit, so a cost estimate (PLAN §11.3). " +
				"Counted per attempt; a retried message is billed per attempt that reached a provider.",
		}, []string{"encoding"}),
	}
	reg.MustRegister(m.segments)
	return m
}
