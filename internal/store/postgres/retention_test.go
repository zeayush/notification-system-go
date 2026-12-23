package postgres_test

import (
	"testing"
	"time"

	"github.com/zeayush/notification-system-go/internal/store/postgres"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
)

func TestMaintenanceDue(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	if due := must(st.MaintenanceDue(ctx, postgres.JobRetention, 24*time.Hour))(t); !due {
		t.Fatal("never run: want due")
	}
	if err := st.MarkMaintenance(ctx, postgres.JobRetention); err != nil {
		t.Fatal(err)
	}
	if due := must(st.MaintenanceDue(ctx, postgres.JobRetention, 24*time.Hour))(t); due {
		t.Fatal("just ran: want not due")
	}
	exec(t, db, `UPDATE maintenance SET last_run_at = now() - interval '25 hours'`)
	if due := must(st.MaintenanceDue(ctx, postgres.JobRetention, 24*time.Hour))(t); !due {
		t.Fatal("ran 25h ago: want due")
	}
	if err := st.MarkMaintenance(ctx, postgres.JobRetention); err != nil { // the upsert path
		t.Fatal(err)
	}
}

func TestRetention_EventsBelowTheBoundaryGo(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SENT"})
	exec(t, db, `INSERT INTO delivery_events (delivery_id, type, at)
	             SELECT $1, 'sent', now() - interval '40 days' FROM generate_series(1, 25)`, id)
	exec(t, db, `INSERT INTO delivery_events (delivery_id, type) SELECT $1, 'delivered' FROM generate_series(1, 3)`, id)

	boundary := must(st.EventsBoundary(ctx, 30*24*time.Hour))(t)
	var deleted int64
	for {
		n := must(st.DeleteEvents(ctx, boundary, 10))(t)
		deleted += n
		if n < 10 {
			break
		}
	}
	var left int
	_ = db.QueryRow(ctx, `SELECT count(*) FROM delivery_events WHERE type = 'delivered'`).Scan(&left)
	if deleted != 25 || left != 3 {
		t.Fatalf("deleted %d, %d recent left; want 25, 3", deleted, left)
	}

	// Nothing recent: the boundary is past the newest event, so all go.
	exec(t, db, `UPDATE delivery_events SET at = now() - interval '40 days'`)
	boundary = must(st.EventsBoundary(ctx, 30*24*time.Hour))(t)
	if n := must(st.DeleteEvents(ctx, boundary, 100))(t); n != 3 {
		t.Fatalf("deleted %d; want the last 3", n)
	}
	if b := must(st.EventsBoundary(ctx, 30*24*time.Hour))(t); b != 1 {
		t.Errorf("empty table boundary = %d; want 1", b)
	}
}

func TestRetention_ReceiptsAndResponses(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	exec(t, db, `INSERT INTO pending_receipts (provider, provider_msg_id, event, payload, received_at)
	             VALUES ('msg91', 'old', 'DELIVERED', '{}', now() - interval '8 days'),
	                    ('msg91', 'new', 'DELIVERED', '{}', now())`)
	if n := must(st.DeleteReceipts(ctx, 7*24*time.Hour, 100))(t); n != 1 {
		t.Errorf("receipts deleted = %d; want 1", n)
	}

	old := pgtest.InsertNotification(t, db, pgtest.NotificationRow{})
	recent := pgtest.InsertNotification(t, db, pgtest.NotificationRow{})
	exec(t, db, `UPDATE notifications SET response = '{"id":"x"}'`)
	exec(t, db, `UPDATE notifications SET created_at = now() - interval '8 days' WHERE id = $1`, old)
	if n := must(st.ClearResponses(ctx, 7*24*time.Hour, 100))(t); n != 1 {
		t.Fatalf("responses cleared = %d; want 1", n)
	}
	var oldNull, recentNull bool
	_ = db.QueryRow(ctx, `SELECT response IS NULL FROM notifications WHERE id = $1`, old).Scan(&oldNull)
	_ = db.QueryRow(ctx, `SELECT response IS NULL FROM notifications WHERE id = $1`, recent).Scan(&recentNull)
	if !oldNull || recentNull {
		t.Errorf("old cleared %v, recent cleared %v; want true, false", oldNull, recentNull)
	}
	if n := must(st.ClearResponses(ctx, 7*24*time.Hour, 100))(t); n != 0 {
		t.Errorf("second pass cleared %d; want 0", n)
	}
}
