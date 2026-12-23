package fanout

import "github.com/prometheus/client_golang/prometheus"

// Metrics are the broadcast path's metrics. One instance per process, shared
// by whichever of the service, planner, chunker and finaliser it runs.
type Metrics struct {
	accepted     prometheus.Counter
	planned      prometheus.Counter
	chunks       *prometheus.CounterVec
	rows         prometheus.Counter
	chunkSeconds prometheus.Histogram
	backpressure prometheus.Counter
	finalised    *prometheus.CounterVec
}

// NewMetrics registers the broadcast metrics with reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		accepted: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "notif_broadcasts_accepted_total",
			Help: "Broadcasts accepted (202), excluding replays.",
		}),
		planned: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "notif_broadcasts_planned_total",
			Help: "Broadcasts split into chunks by the planner.",
		}),
		chunks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_fanout_chunks_total",
			Help: "Chunks processed by chunk workers, by result (done, skipped, failed).",
		}, []string{"result"}),
		rows: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "notif_fanout_rows_total",
			Help: "Delivery rows inserted by chunk workers, SKIPPED ones included.",
		}),
		chunkSeconds: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "notif_fanout_chunk_seconds",
			Help:    "Time to expand one chunk, from reading recipients to finishing, back-pressure excluded.",
			Buckets: []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5},
		}),
		backpressure: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "notif_fanout_backpressure_seconds_total",
			Help: "Time chunk workers spent held by the bulk-stream watermark.",
		}),
		finalised: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_broadcasts_finalised_total",
			Help: "Broadcast transitions made by the finaliser, by status reached (DISPATCHED, COMPLETED, CANCELLED).",
		}, []string{"status"}),
	}
	reg.MustRegister(m.accepted, m.planned, m.chunks, m.rows, m.chunkSeconds, m.backpressure, m.finalised)
	return m
}
