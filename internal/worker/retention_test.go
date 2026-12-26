package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/zeayush/notification-system-go/internal/platform/run"
)

// fakeRetentionStore holds rows per kind and deletes up to batch per call.
type fakeRetentionStore struct {
	locked, due bool
	rows        map[string]int64
	calls       map[string]int
	failOn      string
	marked      bool
}

func (f *fakeRetentionStore) TryAdvisoryLock(context.Context, int64) (func(), bool, error) {
	return func() {}, !f.locked, nil
}

func (f *fakeRetentionStore) MaintenanceDue(context.Context, string, time.Duration) (bool, error) {
	return f.due, nil
}

func (f *fakeRetentionStore) MarkMaintenance(context.Context, string) error {
	f.marked = true
	return nil
}

func (f *fakeRetentionStore) EventsBoundary(context.Context, time.Duration) (int64, error) {
	return 1, nil
}

func (f *fakeRetentionStore) take(kind string, batch int) (int64, error) {
	f.calls[kind]++
	if kind == f.failOn {
		return 0, errors.New("boom")
	}
	n := min(f.rows[kind], int64(batch))
	f.rows[kind] -= n
	return n, nil
}

func (f *fakeRetentionStore) DeleteEvents(_ context.Context, _ int64, batch int) (int64, error) {
	return f.take("events", batch)
}

func (f *fakeRetentionStore) DeleteReceipts(_ context.Context, _ time.Duration, batch int) (int64, error) {
	return f.take("receipts", batch)
}

func (f *fakeRetentionStore) ClearResponses(_ context.Context, _ time.Duration, batch int) (int64, error) {
	return f.take("responses", batch)
}

func newRetention(t *testing.T, st *fakeRetentionStore) *Retention {
	t.Helper()
	reg := prometheus.NewRegistry()
	return NewRetention(st, RetentionConfig{
		LockKey: 1, Job: "retention", Check: time.Hour, Every: 24 * time.Hour,
		Events: 30 * 24 * time.Hour, Receipts: 7 * 24 * time.Hour, Responses: 7 * 24 * time.Hour,
		Batch: 10,
	}, discard(), run.NewMetrics(reg), reg)
}

func TestRetention_DrainsEveryKindThenMarks(t *testing.T) {
	t.Parallel()
	st := &fakeRetentionStore{due: true, rows: map[string]int64{"events": 25, "receipts": 10, "responses": 0}, calls: map[string]int{}}
	if err := newRetention(t, st).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	for kind, left := range st.rows {
		if left != 0 {
			t.Errorf("%s: %d rows left", kind, left)
		}
	}
	// 25 in batches of 10: 10, 10, 5. Exactly 10 needs a second, empty call.
	if st.calls["events"] != 3 || st.calls["receipts"] != 2 || st.calls["responses"] != 1 {
		t.Errorf("calls = %v; want events 3, receipts 2, responses 1", st.calls)
	}
	if !st.marked {
		t.Error("finished run not marked")
	}
}

func TestRetention_NotDueOrLockedDoesNothing(t *testing.T) {
	t.Parallel()
	for name, st := range map[string]*fakeRetentionStore{
		"not due": {due: false},
		"locked":  {due: true, locked: true},
	} {
		st.rows, st.calls = map[string]int64{"events": 5}, map[string]int{}
		if err := newRetention(t, st).Pass(t.Context()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(st.calls) != 0 || st.marked {
			t.Errorf("%s: calls %v, marked %v; want nothing", name, st.calls, st.marked)
		}
	}
}

// A failed step leaves the run unmarked, so the next check retries it.
func TestRetention_FailureIsNotMarked(t *testing.T) {
	t.Parallel()
	st := &fakeRetentionStore{due: true, rows: map[string]int64{}, calls: map[string]int{}, failOn: "receipts"}
	if err := newRetention(t, st).Pass(t.Context()); err == nil {
		t.Fatal("want the step's error")
	}
	if st.marked || st.calls["responses"] != 0 {
		t.Errorf("marked %v, responses calls %d; want false, 0", st.marked, st.calls["responses"])
	}
}
