package worker

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/queue"
	"github.com/zeayush/notification-system-go/internal/template"
)

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newMetrics() *Metrics { return NewMetrics(prometheus.NewRegistry()) }

// calls records the order of side effects across fakes.
type calls struct {
	mu  sync.Mutex
	log []string
}

func (c *calls) add(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log = append(c.log, fmt.Sprintf(format, args...))
}

func (c *calls) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.log...)
}

// fakeStore is a deliveryStore. claim decides what ClaimBatch returns; apply
// fails its first applyFailures calls.
type fakeStore struct {
	calls         *calls
	claim         func(ids []uuid.UUID) ([]domain.ClaimedDelivery, error)
	applyFailures int

	mu      sync.Mutex
	applied [][]domain.Outcome
}

func (f *fakeStore) ClaimBatch(_ context.Context, ids []uuid.UUID, _, _ time.Duration) ([]domain.ClaimedDelivery, error) {
	f.calls.add("claim %d", len(ids))
	if f.claim == nil {
		return nil, nil
	}
	return f.claim(ids)
}

func (f *fakeStore) ApplyOutcomes(_ context.Context, outs []domain.Outcome) ([]uuid.UUID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.applyFailures > 0 {
		f.applyFailures--
		f.calls.add("apply failed")
		return nil, fmt.Errorf("database down")
	}
	f.calls.add("apply %d", len(outs))
	f.applied = append(f.applied, outs)
	ids := make([]uuid.UUID, len(outs))
	for i, o := range outs {
		ids[i] = o.DeliveryID
	}
	return ids, nil
}

func (f *fakeStore) applyCalls() [][]domain.Outcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]domain.Outcome(nil), f.applied...)
}

// fakeStreams is a streams that records acks and delays.
type fakeStreams struct {
	calls *calls

	mu      sync.Mutex
	acked   []string
	delayed []queue.DelayedItem
}

func (f *fakeStreams) Read(ctx context.Context, _, _, _ string, _ int, block time.Duration) ([]queue.Msg, error) {
	select { // behave like an empty stream
	case <-ctx.Done():
	case <-time.After(block):
	}
	return nil, nil
}

func (f *fakeStreams) Reclaim(context.Context, string, string, string, time.Duration, int) ([]queue.Msg, error) {
	return nil, nil
}

func (f *fakeStreams) AckDel(_ context.Context, _, _ string, ids []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls.add("ack %d", len(ids))
	f.acked = append(f.acked, ids...)
	return nil
}

func (f *fakeStreams) Delay(_ context.Context, items []queue.DelayedItem) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls.add("delay %d", len(items))
	f.delayed = append(f.delayed, items...)
	return nil
}

func (f *fakeStreams) ackedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.acked...)
}

// fakeRenderer returns out, or err.
type fakeRenderer struct {
	out template.Rendered
	err error
	got []domain.TemplateRef
}

func (f *fakeRenderer) Render(_ context.Context, ref domain.TemplateRef, _ template.Vars) (template.Rendered, error) {
	f.got = append(f.got, ref)
	return f.out, f.err
}
