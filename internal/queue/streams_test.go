package queue_test

import (
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/queue"
	"github.com/zeayush/notification-system-go/internal/testutil/redistest"
)

func TestMain(m *testing.M) { redistest.Main(m) }

const stream = "q:sms:high"

func newQueue(t *testing.T) (*queue.Queue, *redis.Client) {
	t.Helper()
	rdb := redistest.New(t)
	q := queue.New(rdb, slog.New(slog.DiscardHandler))
	if err := q.EnsureGroups(t.Context()); err != nil {
		t.Fatal(err)
	}
	return q, rdb
}

func items(n int) []queue.Item {
	out := make([]queue.Item, n)
	for i := range out {
		out[i] = queue.Item{Stream: stream, DeliveryID: uuid.Must(uuid.NewV7())}
	}
	return out
}

func ids(msgs []queue.Msg) []uuid.UUID {
	out := make([]uuid.UUID, len(msgs))
	for i, m := range msgs {
		out[i] = m.DeliveryID
	}
	return out
}

func streamIDs(msgs []queue.Msg) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.StreamID
	}
	return out
}

func TestStreamNames(t *testing.T) {
	t.Parallel()
	if got := queue.StreamFor(domain.ChannelSMS, domain.PriorityHigh); got != "q:sms:high" {
		t.Errorf("StreamFor = %q", got)
	}
	want := []string{"q:push:high", "q:push:bulk", "q:email:high", "q:email:bulk", "q:sms:high", "q:sms:bulk"}
	if got := queue.DeliveryStreams(); !slices.Equal(got, want) {
		t.Errorf("DeliveryStreams = %v, want %v", got, want)
	}
}

func TestEnqueueReadAckDel(t *testing.T) {
	t.Parallel()
	q, _ := newQueue(t)
	ctx := t.Context()
	in := items(1200) // more than one pipeline chunk

	if err := q.Enqueue(ctx, in); err != nil {
		t.Fatal(err)
	}
	if n, err := q.Depth(ctx, stream); err != nil || n != 1200 {
		t.Fatalf("depth = %d, %v; want 1200", n, err)
	}

	msgs, err := q.Read(ctx, stream, queue.GroupWorkers, "c1", 50, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids(msgs), ids(asMsgs(in[:50])); !slices.Equal(got, want) {
		t.Fatalf("read %d IDs, not the first 50 in order", len(got))
	}
	if n, _ := q.Pending(ctx, stream, queue.GroupWorkers); n != 50 {
		t.Errorf("pending after read = %d, want 50", n)
	}

	if err := q.AckDel(ctx, stream, queue.GroupWorkers, streamIDs(msgs)); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.Depth(ctx, stream); n != 1150 {
		t.Errorf("depth after ack = %d, want 1150", n)
	}
	if n, _ := q.Pending(ctx, stream, queue.GroupWorkers); n != 0 {
		t.Errorf("pending after ack = %d, want 0", n)
	}
	if err := q.AckDel(ctx, stream, queue.GroupWorkers, nil); err != nil {
		t.Errorf("AckDel(nil) = %v", err)
	}
}

func asMsgs(its []queue.Item) []queue.Msg {
	out := make([]queue.Msg, len(its))
	for i, it := range its {
		out[i] = queue.Msg{DeliveryID: it.DeliveryID}
	}
	return out
}

func TestReadTimeoutReturnsNothing(t *testing.T) {
	t.Parallel()
	q, _ := newQueue(t)
	msgs, err := q.Read(t.Context(), stream, queue.GroupWorkers, "c1", 10, 50*time.Millisecond)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("Read on an empty stream = %v, %v; want nothing and no error", msgs, err)
	}
}

// A5 regression test: after a wipe, the API (or the sweeper) XADDs before any
// worker recreates the group. The group must be recreated at 0, not $, or those
// entries are skipped.
func TestReadRecreatesGroupAtZeroAfterWipe(t *testing.T) {
	t.Parallel()
	q, rdb := newQueue(t)
	ctx := t.Context()
	if err := rdb.FlushDB(ctx).Err(); err != nil { // this test's own logical DB only
		t.Fatal(err)
	}
	in := items(3)
	if err := q.Enqueue(ctx, in); err != nil {
		t.Fatal(err)
	}

	msgs, err := q.Read(ctx, stream, queue.GroupWorkers, "c1", 10, 100*time.Millisecond)
	if err != nil {
		t.Fatalf("Read after wipe: %v", err)
	}
	if got, want := ids(msgs), ids(asMsgs(in)); !slices.Equal(got, want) {
		t.Fatalf("read %v after wipe, want the 3 entries added before the group existed", got)
	}
}

func TestEnsureGroupsIsIdempotent(t *testing.T) {
	t.Parallel()
	q, _ := newQueue(t)
	if err := q.EnsureGroups(t.Context()); err != nil {
		t.Fatalf("second EnsureGroups: %v", err)
	}
}

func TestPoisonEntriesAreRemoved(t *testing.T) {
	t.Parallel()
	q, rdb := newQueue(t)
	ctx := t.Context()
	for _, values := range []any{
		[]any{"d", "not-a-uuid"},
		[]any{"x", "no delivery field"},
	} {
		if err := rdb.XAdd(ctx, &redis.XAddArgs{Stream: stream, Values: values}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	good := items(1)
	if err := q.Enqueue(ctx, good); err != nil {
		t.Fatal(err)
	}

	msgs, err := q.Read(ctx, stream, queue.GroupWorkers, "c1", 10, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].DeliveryID != good[0].DeliveryID {
		t.Fatalf("read %v, want only the well-formed entry", msgs)
	}
	if n, _ := q.Depth(ctx, stream); n != 1 {
		t.Errorf("depth = %d, want 1: poison entries deleted", n)
	}
	if n, _ := q.Pending(ctx, stream, queue.GroupWorkers); n != 1 {
		t.Errorf("pending = %d, want 1: poison entries acked", n)
	}
}

func TestReclaimTakesOverIdleEntries(t *testing.T) {
	t.Parallel()
	q, _ := newQueue(t)
	ctx := t.Context()
	in := items(5)
	if err := q.Enqueue(ctx, in); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Read(ctx, stream, queue.GroupWorkers, "dead", 5, 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}

	if msgs, err := q.Reclaim(ctx, stream, queue.GroupWorkers, "alive", time.Hour, 10); err != nil || len(msgs) != 0 {
		t.Fatalf("Reclaim of fresh entries = %v, %v; want none", msgs, err)
	}
	time.Sleep(20 * time.Millisecond)
	msgs, err := q.Reclaim(ctx, stream, queue.GroupWorkers, "alive", 10*time.Millisecond, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids(msgs), ids(asMsgs(in)); !slices.Equal(got, want) {
		t.Fatalf("reclaimed %v, want all 5", got)
	}
	if n, _ := q.Pending(ctx, stream, queue.GroupWorkers); n != 5 {
		t.Errorf("pending = %d, want 5 (now owned by the reclaimer)", n)
	}
}
