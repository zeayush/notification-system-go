package queue_test

import (
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/zeayush/notification-system-go/internal/queue"
)

func TestMoveDueMovesOnlyDueItems(t *testing.T) {
	t.Parallel()
	q, rdb := newQueue(t)
	ctx := t.Context()
	now := time.Now()
	due, future := items(1)[0], items(1)[0]
	if err := q.Delay(ctx, []queue.DelayedItem{
		{Item: due, Due: now.Add(-time.Second)},
		{Item: future, Due: now.Add(time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}

	n, err := q.MoveDue(ctx, now, 500)
	if err != nil || n != 1 {
		t.Fatalf("MoveDue = %d, %v; want 1", n, err)
	}
	msgs, err := q.Read(ctx, stream, queue.GroupWorkers, "c1", 10, 10*time.Millisecond)
	if err != nil || len(msgs) != 1 || msgs[0].DeliveryID != due.DeliveryID {
		t.Fatalf("read = %+v, %v; want the due item", msgs, err)
	}
	if n, _ := rdb.ZCard(ctx, queue.KeyDelayed).Result(); n != 1 {
		t.Errorf("ZCARD = %d; want the future item left", n)
	}
}

func TestMoveDueDropsMalformedMembers(t *testing.T) {
	t.Parallel()
	q, rdb := newQueue(t)
	ctx := t.Context()
	good := items(1)[0]
	if err := rdb.ZAdd(ctx, queue.KeyDelayed,
		redis.Z{Score: 1, Member: "no-separator"},
		redis.Z{Score: 2, Member: "|" + uuid.NewString()},
		redis.Z{Score: 3, Member: queue.DelayedMember(good)},
	).Err(); err != nil {
		t.Fatal(err)
	}
	n, err := q.MoveDue(ctx, time.Now(), 500)
	if err != nil || n != 3 {
		t.Fatalf("MoveDue = %d, %v; want 3 removed", n, err)
	}
	if n, _ := rdb.XLen(ctx, stream).Result(); n != 1 {
		t.Errorf("XLEN = %d; want the good item moved", n)
	}
	if n, _ := rdb.ZCard(ctx, queue.KeyDelayed).Result(); n != 0 {
		t.Errorf("ZCARD = %d; want malformed members removed too", n)
	}
}

// The atomicity claim: concurrent movers never move one member twice.
func TestMoveDueRacingMovers(t *testing.T) {
	t.Parallel()
	q, rdb := newQueue(t)
	ctx := t.Context()
	const total = 5000
	past := time.Now().Add(-time.Minute)
	delayed := make([]queue.DelayedItem, total)
	for i, it := range items(total) {
		if i%2 == 1 { // spread over two streams
			it.Stream = "q:email:bulk"
		}
		delayed[i] = queue.DelayedItem{Item: it, Due: past}
	}
	if err := q.Delay(ctx, delayed); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := q.MoveAllDue(ctx, time.Now, 100); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for q.MoveAllDue(ctx, time.Now, 500) == nil { // drain whatever the capped calls left
		if n, _ := rdb.ZCard(ctx, queue.KeyDelayed).Result(); n == 0 {
			break
		}
	}

	a, _ := rdb.XLen(ctx, stream).Result()
	b, _ := rdb.XLen(ctx, "q:email:bulk").Result()
	if a+b != total {
		t.Fatalf("XLEN total = %d; want exactly %d", a+b, total)
	}
}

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
