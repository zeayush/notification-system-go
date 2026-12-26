package queue

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
)

// collectTimeout bounds one scrape's Redis round trip.
const collectTimeout = time.Second

// Collector reports queue depth at scrape time (PLAN §19): XLEN and the
// pending (delivered, unacked) count of every stream, and the size of the
// delayed set. Computed on demand, so there is no loop to keep in step.
//
// Register it in exactly one process (the one with the mover role): every
// replica would report the same numbers, and a dashboard that sums them
// would show double the backlog.
//
// On a Redis error it reports nothing, not zeros. A gap in the graph is
// honest; a drop to zero during an outage looks like recovery.
type Collector struct {
	q       *Queue
	depth   *prometheus.Desc
	pending *prometheus.Desc
	delayed *prometheus.Desc
}

// NewCollector returns a Collector over q.
func NewCollector(q *Queue) *Collector {
	return &Collector{
		q: q,
		depth: prometheus.NewDesc("notif_queue_depth",
			"Entries in a stream (XLEN): waiting plus delivered-but-unacked.", []string{"stream"}, nil),
		pending: prometheus.NewDesc("notif_queue_pending",
			"Entries delivered to a consumer and not yet acked (XPENDING).", []string{"stream"}, nil),
		delayed: prometheus.NewDesc("notif_delayed_size",
			"Deliveries waiting in the delayed set for their time (ZCARD q:delayed).", nil, nil),
	}
}

// Describe implements prometheus.Collector.
func (c *Collector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.depth
	ch <- c.pending
	ch <- c.delayed
}

type streamCmds struct {
	name    string
	xlen    *redis.IntCmd
	pending *redis.XPendingCmd
}

// Collect implements prometheus.Collector: one pipeline, collectTimeout.
func (c *Collector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), collectTimeout)
	defer cancel()

	groups := map[string]string{StreamFanout: GroupFanout}
	for _, s := range DeliveryStreams() {
		groups[s] = GroupWorkers
	}
	pipe := c.q.rdb.Pipeline()
	cmds := make([]streamCmds, 0, len(groups))
	for stream, group := range groups {
		cmds = append(cmds, streamCmds{
			name: stream, xlen: pipe.XLen(ctx, stream), pending: pipe.XPending(ctx, stream, group),
		})
	}
	zcard := pipe.ZCard(ctx, KeyDelayed)
	// Exec reports the first failed command, and a missing group (NOGROUP)
	// on one stream is not an outage, so replies are checked one by one below.
	// Any other error means the round trip failed. It has to come from Exec:
	// when go-redis can't get a connection it returns the error there and
	// leaves the commands without one, so they look like successes with nil
	// results. ZCARD can't fail on a reachable Redis (a missing key is 0), so
	// its error means the connection broke part-way through the replies.
	if _, err := pipe.Exec(ctx); (err != nil && !isReply(err)) || zcard.Err() != nil {
		return // report nothing
	}

	for _, s := range cmds {
		if n, err := s.xlen.Result(); err == nil {
			ch <- prometheus.MustNewConstMetric(c.depth, prometheus.GaugeValue, float64(n), s.name)
		}
		switch p, err := s.pending.Result(); {
		case err == nil:
			ch <- prometheus.MustNewConstMetric(c.pending, prometheus.GaugeValue, float64(p.Count), s.name)
		case errors.Is(err, redis.Nil), isNoGroup(err):
			// No stream or no group yet: nothing is pending.
			ch <- prometheus.MustNewConstMetric(c.pending, prometheus.GaugeValue, 0, s.name)
		}
	}
	ch <- prometheus.MustNewConstMetric(c.delayed, prometheus.GaugeValue, float64(zcard.Val()))
}

// isReply reports whether err is a reply from Redis (an error reply or nil), as
// opposed to a failure to reach it.
func isReply(err error) bool {
	var reply redis.Error
	return errors.As(err, &reply)
}

// isNoGroup reports Redis's NOGROUP error: the stream or its group doesn't
// exist (yet, or since a wipe).
func isNoGroup(err error) bool {
	return err != nil && strings.HasPrefix(err.Error(), "NOGROUP")
}
