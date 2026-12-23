package queue_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/zeayush/notification-system-go/internal/queue"
)

func TestFanoutEnqueueReadAck(t *testing.T) {
	t.Parallel()
	q, rdb := newQueue(t)
	ctx := t.Context()
	id := uuid.Must(uuid.NewV7())
	in := []queue.FanoutItem{{NotificationID: id, ChunkNo: 0}, {NotificationID: id, ChunkNo: 1}}
	if err := q.EnqueueFanout(ctx, in); err != nil {
		t.Fatal(err)
	}
	// One poison entry: removed, never returned.
	if err := rdb.XAdd(ctx, &redis.XAddArgs{Stream: queue.StreamFanout, Values: []any{"n", id.String(), "c", "x"}}).Err(); err != nil {
		t.Fatal(err)
	}

	msgs, err := q.ReadFanout(ctx, "c1", 10, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]queue.FanoutItem, len(msgs))
	for i, m := range msgs {
		got[i] = m.FanoutItem
	}
	if !slices.Equal(got, in) {
		t.Fatalf("read %v, want %v", got, in)
	}
	for _, m := range msgs {
		if err := q.AckFanout(ctx, m.StreamID); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := q.Depth(ctx, queue.StreamFanout); n != 0 {
		t.Errorf("depth = %d, want 0", n)
	}
}

func TestFanoutReclaim(t *testing.T) {
	t.Parallel()
	q, _ := newQueue(t)
	ctx := t.Context()
	in := []queue.FanoutItem{{NotificationID: uuid.Must(uuid.NewV7()), ChunkNo: 7}}
	if err := q.EnqueueFanout(ctx, in); err != nil {
		t.Fatal(err)
	}
	if _, err := q.ReadFanout(ctx, "dead", 1, 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	msgs, err := q.ReclaimFanout(ctx, "alive", 10*time.Millisecond, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].FanoutItem != in[0] {
		t.Fatalf("reclaimed %v, want %v", msgs, in)
	}
}
