package worker

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
)

type writerHarness struct {
	w        *writer
	store    *fakeStore
	streams  *fakeStreams
	calls    *calls
	released atomic.Int64
	in       chan domain.Outcome
	done     chan error
}

// startWriter runs a writer in the current synctest bubble.
func startWriter(ctx context.Context, flushEvery time.Duration, applyFailures int) *writerHarness {
	c := &calls{}
	h := &writerHarness{
		store:   &fakeStore{calls: c, applyFailures: applyFailures},
		streams: &fakeStreams{calls: c},
		calls:   c,
		in:      make(chan domain.Outcome),
		done:    make(chan error, 1),
	}
	h.w = &writer{
		store:      h.store,
		streams:    h.streams,
		stream:     "q:email:high",
		channel:    domain.ChannelEmail,
		priority:   domain.PriorityHigh,
		flushEvery: flushEvery,
		maxBatch:   maxFlushBatch,
		release:    func(n int) { h.released.Add(int64(n)) },
		log:        discard(),
		metrics:    newMetrics(),
	}
	go func() { h.done <- h.w.run(ctx, h.in) }()
	return h
}

func outcome(i int, next domain.Status) domain.Outcome {
	return domain.Outcome{
		DeliveryID: uuid.Must(uuid.NewV7()), Attempt: 1, Next: next,
		StreamID: fmt.Sprintf("%d-0", i+1), NextAttemptAt: t0,
	}
}

func TestWriter_FlushEveryOutcomeWhenWindowIsZero(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := startWriter(t.Context(), 0, 0)
		for i := range 3 {
			h.in <- outcome(i, domain.StatusSent)
			synctest.Wait()
		}
		if n := len(h.store.applyCalls()); n != 3 {
			t.Fatalf("%d ApplyOutcomes calls; want 3", n)
		}
		close(h.in)
		if err := <-h.done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestWriter_BatchesWithinTheWindow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := startWriter(t.Context(), 100*time.Millisecond, 0)
		for i := range 10 {
			h.in <- outcome(i, domain.StatusSent)
			time.Sleep(5 * time.Millisecond) // all ten within 50ms
		}
		synctest.Wait()
		if n := len(h.store.applyCalls()); n != 0 {
			t.Fatalf("flushed before the window closed (%d calls)", n)
		}
		time.Sleep(60 * time.Millisecond) // the window, armed by the first outcome, has now closed
		synctest.Wait()
		calls := h.store.applyCalls()
		if len(calls) != 1 || len(calls[0]) != 10 || h.released.Load() != 10 {
			t.Fatalf("%d flushes, released %d; want one flush of 10", len(calls), h.released.Load())
		}
		close(h.in)
		if err := <-h.done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestWriter_FullBatchFlushesWithoutWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := startWriter(t.Context(), time.Hour, 0)
		for i := range maxFlushBatch {
			h.in <- outcome(i, domain.StatusSent)
		}
		synctest.Wait()
		if calls := h.store.applyCalls(); len(calls) != 1 || len(calls[0]) != maxFlushBatch {
			t.Fatalf("flushes = %d; want one of %d without waiting for the hour", len(calls), maxFlushBatch)
		}
		close(h.in)
		if err := <-h.done; err != nil {
			t.Fatal(err)
		}
	})
}

// Delay, apply, ack in that order, and a retried flush resumes instead of repeating Delay/Apply.
func TestWriter_OrderAndRetryResumes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := startWriter(t.Context(), 0, 2)
		h.in <- outcome(1, domain.StatusRetry)
		time.Sleep(time.Second) // two backoffs: 100ms, 200ms
		synctest.Wait()
		want := []string{"delay 1", "apply failed", "apply failed", "apply 1", "ack 1"}
		if got := h.calls.all(); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("calls = %v; want %v", got, want)
		}
		if h.released.Load() != 1 {
			t.Fatalf("released %d permits; want 1", h.released.Load())
		}
		close(h.in)
		if err := <-h.done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestWriter_CloseFlushesTheRemainder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		h := startWriter(ctx, time.Hour, 0)
		for i := range 7 {
			h.in <- outcome(i, domain.StatusSent)
		}
		cancel() // shutdown: the pool's ctx is cancelled before outcomes closes
		close(h.in)
		if err := <-h.done; err != nil {
			t.Fatal(err)
		}
		if calls := h.store.applyCalls(); len(calls) != 1 || len(calls[0]) != 7 || len(h.streams.ackedIDs()) != 7 {
			t.Fatalf("final flush: %d calls, %d acks", len(calls), len(h.streams.ackedIDs()))
		}
	})
}

func TestPrepare_ScrubsAndTruncates(t *testing.T) {
	t.Parallel()
	o := prepare(domain.Outcome{LastError: "550 asha@example.com unknown " + strings.Repeat("é", 1000)})
	if strings.Contains(o.LastError, "asha@example.com") {
		t.Errorf("address not scrubbed: %q", o.LastError[:60])
	}
	if len(o.LastError) > maxLastError || !strings.HasSuffix(o.LastError, "é") {
		t.Errorf("len %d, ends %q; want ≤ %d bytes ending on a whole rune", len(o.LastError), o.LastError[len(o.LastError)-2:], maxLastError)
	}
}
