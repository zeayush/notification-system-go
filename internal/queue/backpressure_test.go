package queue_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zeayush/notification-system-go/internal/queue"
)

type fakeDepth struct {
	mu    sync.Mutex
	depth int64
	err   error
}

func (f *fakeDepth) Depth(context.Context, string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.depth, f.err
}

func (f *fakeDepth) set(d int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.depth = d
}

func TestWatermarkHysteresis(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		src := &fakeDepth{depth: 50}
		w := queue.NewWatermark(src, []string{"s"}, queue.WatermarkConfig{High: 100, Low: 20, Poll: time.Second})
		ctx := t.Context()

		if waited, err := w.Wait(ctx); err != nil || waited != 0 {
			t.Fatalf("under the watermark: waited %v, %v; want 0", waited, err)
		}

		src.set(100)
		done := make(chan time.Duration)
		go func() {
			waited, _ := w.Wait(ctx)
			done <- waited
		}()
		synctest.Wait()

		time.Sleep(3 * time.Second)
		src.set(50) // below High but above Low: still paused
		time.Sleep(3 * time.Second)
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("Wait returned above the low watermark")
		default:
		}

		src.set(20)
		if waited := <-done; waited < 6*time.Second || waited > 8*time.Second {
			t.Errorf("waited %v, want about 7s", waited)
		}
		// Resumed: 50 no longer pauses.
		src.set(50)
		if waited, _ := w.Wait(ctx); waited != 0 {
			t.Errorf("after resuming at 50: waited %v, want 0", waited)
		}
	})
}

func TestWatermarkCancelAndError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		src := &fakeDepth{depth: 500}
		w := queue.NewWatermark(src, []string{"a", "b"}, queue.WatermarkConfig{High: 100, Low: 10, Poll: time.Second})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if _, err := w.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Wait = %v, want DeadlineExceeded", err)
		}

		boom := errors.New("redis down")
		src.mu.Lock()
		src.err = boom
		src.mu.Unlock()
		if _, err := w.Wait(t.Context()); !errors.Is(err, boom) {
			t.Errorf("Wait = %v, want the depth error", err)
		}
	})
}

func TestBulkStreams(t *testing.T) {
	t.Parallel()
	got := queue.BulkStreams()
	if len(got) != 3 || got[0] != "q:push:bulk" {
		t.Errorf("BulkStreams = %v", got)
	}
}
