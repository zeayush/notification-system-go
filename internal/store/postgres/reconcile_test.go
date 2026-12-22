package postgres_test

import (
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
)

func countRows(t *testing.T, db *pgxpool.Pool, sql string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(t.Context(), sql).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The receipt race (PLAN §24.8 E): MSG91's DLR arrives before the worker has
// stored the request ID. It is parked unmatched, then applied once SENT is
// written, with exactly one delivered event.
func TestReconcile_EarlyDLRIsAppliedOnceSent(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SENDING", Channel: "sms"})
	msgID := "req-" + id.String()

	ev := domain.Event{Type: domain.EventDelivered, Provider: "msg91", At: time.Now()}
	if got, err := st.AdvanceByProviderMsg(ctx, "msg91", msgID, domain.StatusDelivered, ev); err != nil || got != domain.NotFound {
		t.Fatalf("early DLR: %v, %v; want NotFound", got, err)
	}
	if err := st.Park(ctx, domain.PendingReceipt{Provider: "msg91", ProviderMsgID: msgID, To: domain.StatusDelivered, Event: ev}); err != nil {
		t.Fatal(err)
	}

	// Not yet matched: kept, attempts + 1.
	stats, err := st.ReconcilePending(ctx, 100, time.Hour)
	if err != nil || stats.Seen != 1 || stats.Applied != 0 {
		t.Fatalf("before SENT: %+v, %v", stats, err)
	}

	exec(t, db, `UPDATE deliveries SET status = 'SENT', provider = 'msg91', provider_msg_id = $2 WHERE id = $1`, id, msgID)
	stats, err = st.ReconcilePending(ctx, 100, time.Hour)
	if err != nil || stats.Applied != 1 {
		t.Fatalf("after SENT: %+v, %v", stats, err)
	}
	if s := pgtest.Status(t, db, id); s != "DELIVERED" {
		t.Errorf("status %s; want DELIVERED", s)
	}
	if n := eventCount(t, db, id, domain.EventDelivered); n != 1 {
		t.Errorf("%d delivered events; want exactly 1", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM pending_receipts`); n != 0 {
		t.Errorf("%d parked receipts left", n)
	}
}

// A receipt parked while the worker owned the row already has its event: the
// reconciler moves the status without recording it again.
func TestReconcile_RecordedEventIsNotDuplicated(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SENDING"})
	ev := domain.Event{Type: domain.EventOpened, At: time.Now()}
	if got, err := st.AdvanceByID(ctx, id, domain.StatusOpened, ev); err != nil || got != domain.NotYetSent {
		t.Fatalf("%v, %v; want NotYetSent", got, err)
	}
	if err := st.Park(ctx, domain.PendingReceipt{Provider: "tracking", DeliveryID: id, To: domain.StatusOpened, Event: ev, EventRecorded: true}); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `UPDATE deliveries SET status = 'SENT' WHERE id = $1`, id)
	if stats, err := st.ReconcilePending(ctx, 100, time.Hour); err != nil || stats.Applied != 1 {
		t.Fatalf("%+v, %v", stats, err)
	}
	if s := pgtest.Status(t, db, id); s != "OPENED" {
		t.Errorf("status %s", s)
	}
	if n := eventCount(t, db, id, domain.EventOpened); n != 1 {
		t.Errorf("%d opened events; want 1", n)
	}
}

func TestReconcile_OldUnmatchedIsDropped(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	if err := st.Park(ctx, domain.PendingReceipt{
		Provider: "msg91", ProviderMsgID: "never-sent", To: domain.StatusDelivered,
		Event: domain.Event{Type: domain.EventDelivered}, ReceivedAt: time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	stats, err := st.ReconcilePending(ctx, 100, 10*time.Minute)
	if err != nil || stats.Dropped["msg91"] != 1 {
		t.Fatalf("%+v, %v", stats, err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM pending_receipts`); n != 0 {
		t.Errorf("%d left", n)
	}
}

func TestReconcile_ParallelPassesShareRows(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	for range 20 {
		id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SENT"})
		if err := st.Park(ctx, domain.PendingReceipt{
			Provider: "tracking", DeliveryID: id, To: domain.StatusOpened,
			Event: domain.Event{Type: domain.EventOpened}, EventRecorded: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	var (
		mu      sync.Mutex
		applied int
		wg      sync.WaitGroup
	)
	for range 4 {
		wg.Go(func() {
			s, err := st.ReconcilePending(ctx, 20, time.Hour)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			applied += s.Applied
			mu.Unlock()
		})
	}
	wg.Wait()
	if applied != 20 {
		t.Errorf("applied %d; want each of 20 exactly once", applied)
	}
}
