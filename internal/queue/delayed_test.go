package queue_test

import (
	"testing"
	"time"

	"github.com/zeayush/notification-system-go/internal/queue"
)

func TestDelayKeepsOneEntryPerDelivery(t *testing.T) {
	t.Parallel()
	q, rdb := newQueue(t)
	ctx := t.Context()
	it := items(1)[0]
	first := time.Date(2027, 1, 24, 10, 0, 0, 0, time.UTC)
	later := first.Add(time.Minute)

	for _, due := range []time.Time{first, later} {
		if err := q.Delay(ctx, []queue.DelayedItem{{Item: it, Due: due}}); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := rdb.ZCard(ctx, queue.KeyDelayed).Result(); n != 1 {
		t.Fatalf("ZCARD = %d, want 1", n)
	}
	score, err := rdb.ZScore(ctx, queue.KeyDelayed, queue.DelayedMember(it)).Result()
	if err != nil {
		t.Fatal(err)
	}
	if int64(score) != later.UnixMilli() {
		t.Errorf("score = %d, want the later due time %d", int64(score), later.UnixMilli())
	}
}
