package queue_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"

	"github.com/zeayush/notification-system-go/internal/queue"
)

// gauges gathers c and returns name{stream} → value ("" for no label).
func gauges(t *testing.T, c prometheus.Collector) map[string]float64 {
	t.Helper()
	reg := prometheus.NewRegistry()
	reg.MustRegister(c)
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, mf := range mfs {
		for _, m := range mf.GetMetric() {
			key := mf.GetName()
			for _, l := range m.GetLabel() {
				key += "{" + l.GetValue() + "}"
			}
			out[key] = m.GetGauge().GetValue()
		}
	}
	return out
}

func TestCollector_ReportsDepthPendingAndDelayed(t *testing.T) {
	t.Parallel()
	q, _ := newQueue(t)
	ctx := t.Context()
	items := make([]queue.Item, 3)
	for i := range items {
		items[i] = queue.Item{Stream: stream, DeliveryID: uuid.New()}
	}
	if err := q.Enqueue(ctx, items); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Read(ctx, stream, queue.GroupWorkers, "c1", 1, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	if err := q.Delay(ctx, []queue.DelayedItem{
		{Item: queue.Item{Stream: stream, DeliveryID: uuid.New()}, Due: later},
		{Item: queue.Item{Stream: stream, DeliveryID: uuid.New()}, Due: later},
	}); err != nil {
		t.Fatal(err)
	}

	got := gauges(t, queue.NewCollector(q))
	for key, want := range map[string]float64{
		"notif_queue_depth{q:sms:high}":     3,
		"notif_queue_pending{q:sms:high}":   1,
		"notif_queue_depth{q:email:bulk}":   0,
		"notif_queue_pending{q:email:bulk}": 0,
		"notif_queue_pending{q:fanout}":     0,
		"notif_delayed_size":                2,
	} {
		if v, ok := got[key]; !ok || v != want {
			t.Errorf("%s = %v (present %v); want %v", key, v, ok, want)
		}
	}
}

// Redis unreachable: no series at all, rather than zeros that look like an
// empty queue.
func TestCollector_RedisDownReportsNothing(t *testing.T) {
	t.Parallel()
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { _ = rdb.Close() })
	c := queue.NewCollector(queue.New(rdb, slog.New(slog.DiscardHandler)))
	if n := promtest.CollectAndCount(c); n != 0 {
		t.Fatalf("collected %d series with Redis down; want 0", n)
	}
}
