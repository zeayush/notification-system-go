package worker

import (
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/provider"
)

// Metrics are the worker's metrics. Every label comes from a closed set:
// channels, priorities, statuses, provider names (configured, not received),
// sweeper rule names.
type Metrics struct {
	deliveries   *prometheus.CounterVec
	endToEnd     *prometheus.HistogramVec
	send         *prometheus.HistogramVec
	stale        *prometheus.CounterVec
	unclaimed    *prometheus.CounterVec
	flushErrors  *prometheus.CounterVec
	sweepRepairs *prometheus.CounterVec
	rebuilds     prometheus.Counter
	tokens       prometheus.Counter
}

// NewMetrics registers the worker metrics with reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		deliveries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_deliveries_total",
			Help: "Delivery outcomes recorded, by channel, provider and resulting status.",
		}, []string{"channel", "provider", "result"}),
		endToEnd: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "notif_end_to_end_seconds",
			Help:    "From the delivery's creation to its SENT outcome being recorded.",
			Buckets: []float64{.05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 300, 1800},
		}, []string{"channel", "priority"}),
		send: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "notif_provider_send_seconds",
			Help:    "Duration of one provider call, by outcome kind (ok, retryable, permanent, invalid_address).",
			Buckets: []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10},
		}, []string{"channel", "provider", "kind"}),
		stale: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_stale_outcomes_total",
			Help: "Outcomes rejected by the attempt fence (A1): another attempt owned the row. Each is a possible duplicate send.",
		}, []string{"channel"}),
		unclaimed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_unclaimed_entries_total",
			Help: "Stream entries whose row wasn't claimable (settled, not yet due, or leased elsewhere); acked without a send.",
		}, []string{"channel", "priority"}),
		flushErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_writer_flush_errors_total",
			Help: "Outcome flushes that failed and were retried.",
		}, []string{"channel", "priority"}),
		sweepRepairs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_sweeper_repairs_total",
			Help: "Deliveries the sweeper (re)queued, by rule (A3).",
		}, []string{"rule"}),
		rebuilds: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "notif_sweeper_rebuilds_total",
			Help: "Full queue rebuilds after Redis lost its data (R4).",
		}),
		tokens: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "notif_tokens_invalidated_total",
			Help: "Push tokens disabled because the provider called them invalid (uninstalled apps).",
		}),
	}
	reg.MustRegister(m.deliveries, m.endToEnd, m.send, m.stale, m.unclaimed, m.flushErrors, m.sweepRepairs,
		m.rebuilds, m.tokens)
	return m
}

func (m *Metrics) observeSend(ch domain.Channel, providerName string, err error, d time.Duration) {
	kind := "ok"
	if err != nil {
		k, _ := provider.Classify(err)
		kind = k.String()
	}
	m.send.WithLabelValues(string(ch), providerName, kind).Observe(d.Seconds())
}

// observeOutcome records one outcome after its flush. applied is false if the
// fence rejected it.
func (m *Metrics) observeOutcome(ch domain.Channel, p domain.Priority, o domain.Outcome, applied bool, now time.Time) {
	if !applied {
		m.stale.WithLabelValues(string(ch)).Inc()
		return
	}
	providerName := o.Provider
	if providerName == "" {
		providerName = "none" // skipped or expired before any provider call
	}
	m.deliveries.WithLabelValues(string(ch), providerName, strings.ToLower(string(o.Next))).Inc()
	m.tokens.Add(float64(len(o.DisableTokens)))
	if o.Next == domain.StatusSent && !o.CreatedAt.IsZero() {
		m.endToEnd.WithLabelValues(string(ch), string(p)).Observe(now.Sub(o.CreatedAt).Seconds())
	}
}
