package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/semaphore"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/queue"
)

// nopProcessor sends nothing.
type nopProcessor struct{}

func (nopProcessor) Process(_ context.Context, d domain.ClaimedDelivery) domain.Outcome {
	return outcomeFor(d)
}

func testPool(st deliveryStore, s streams) *Pool {
	return NewPool(PoolConfig{
		Channel: domain.ChannelEmail, Priority: domain.PriorityHigh, Size: 1, Batch: 10,
		Block: time.Second, Lease: time.Minute, ReclaimEvery: time.Second, ReclaimIdle: time.Minute,
	}, "host-1", st, s, nopProcessor{}, discard(), newMetrics())
}

// The sweeper may put a delivery on a stream twice (A3). The claim returns
// one row; the first entry gets it and the second is acked.
func TestDispatch_DuplicateEntriesForOneDelivery(t *testing.T) {
	t.Parallel()
	c := &calls{}
	id, settled := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	st := &fakeStore{calls: c, claim: func(ids []uuid.UUID) ([]domain.ClaimedDelivery, error) {
		if len(ids) != 2 {
			t.Errorf("claimed %d IDs; want 2 (deduplicated)", len(ids))
		}
		return []domain.ClaimedDelivery{{Delivery: domain.Delivery{ID: id, Attempts: 1}}}, nil
	}}
	s := &fakeStreams{calls: c}
	p := testPool(st, s)
	sem := semaphore.NewWeighted(20)
	_ = sem.Acquire(t.Context(), 3) // the reader holds one permit per message
	jobs := make(chan domain.ClaimedDelivery, 3)

	msgs := []queue.Msg{{StreamID: "1-0", DeliveryID: id}, {StreamID: "2-0", DeliveryID: settled}, {StreamID: "3-0", DeliveryID: id}}
	if err := p.dispatch(t.Context(), sem, msgs, jobs); err != nil {
		t.Fatal(err)
	}
	close(jobs)
	var got []domain.ClaimedDelivery
	for d := range jobs {
		got = append(got, d)
	}
	if len(got) != 1 || got[0].StreamID != "1-0" {
		t.Fatalf("jobs = %+v; want the delivery once, on its first entry", got)
	}
	if acked := s.ackedIDs(); len(acked) != 2 || acked[0] != "2-0" || acked[1] != "3-0" {
		t.Fatalf("acked %v; want the settled entry and the duplicate", acked)
	}
	// Two permits came back with the acks; one is held by the job.
	if !sem.TryAcquire(19) || sem.TryAcquire(1) {
		t.Fatal("permits: want exactly 19 free")
	}
}

// A failed claim must not ack: the entries stay pending and are reclaimed.
func TestDispatch_ClaimErrorDoesNotAck(t *testing.T) {
	t.Parallel()
	c := &calls{}
	st := &fakeStore{calls: c, claim: func([]uuid.UUID) ([]domain.ClaimedDelivery, error) {
		return nil, errors.New("database down")
	}}
	s := &fakeStreams{calls: c}
	p := testPool(st, s)
	sem := semaphore.NewWeighted(20)
	_ = sem.Acquire(t.Context(), 2)

	msgs := []queue.Msg{{StreamID: "1-0", DeliveryID: uuid.Must(uuid.NewV7())}, {StreamID: "2-0", DeliveryID: uuid.Must(uuid.NewV7())}}
	if err := p.dispatch(t.Context(), sem, msgs, make(chan domain.ClaimedDelivery, 2)); err == nil {
		t.Fatal("dispatch hid the claim error")
	}
	if acked := s.ackedIDs(); len(acked) != 0 {
		t.Fatalf("acked %v after a failed claim", acked)
	}
	if !sem.TryAcquire(20) {
		t.Fatal("the permits were not returned")
	}
}

// Run with an empty stream stops promptly and cleanly on cancel.
func TestPool_RunStopsOnCancel(t *testing.T) {
	t.Parallel()
	c := &calls{}
	p := testPool(&fakeStore{calls: c}, &fakeStreams{calls: c})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pool did not stop")
	}
}
