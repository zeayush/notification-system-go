package httpapi

import (
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// metrics are the API's request metrics. Labels come from closed sets: route is
// the mux pattern (never the raw path), code is the HTTP status.
type metrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	panics   prometheus.Counter
	// trackingErrors counts opens, clicks and unsubscribes that couldn't be
	// recorded. The reader still got the pixel or the redirect.
	trackingErrors *prometheus.CounterVec
}

func newMetrics(reg prometheus.Registerer) *metrics {
	m := &metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_api_requests_total",
			Help: "HTTP requests by route pattern and status code.",
		}, []string{"route", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "notif_api_duration_seconds",
			Help: "HTTP request duration by route pattern.",
			// The target is p99 < 20 ms; the buckets resolve that range.
			Buckets: []float64{.001, .0025, .005, .01, .02, .05, .1, .25, .5, 1},
		}, []string{"route"}),
		panics: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "notif_api_panics_total",
			Help: "Handler panics recovered by the API.",
		}),
		trackingErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_tracking_record_errors_total",
			Help: "Opens, clicks and unsubscribes that failed to record, by kind.",
		}, []string{"kind"}),
	}
	reg.MustRegister(m.requests, m.duration, m.panics, m.trackingErrors)
	return m
}

func (m *metrics) observeRequest(route string, status int, d time.Duration) {
	m.requests.WithLabelValues(route, strconv.Itoa(status)).Inc()
	m.duration.WithLabelValues(route).Observe(d.Seconds())
}
