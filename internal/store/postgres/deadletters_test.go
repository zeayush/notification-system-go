package postgres_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
)

func TestDeadLetters_NewestFirstFilteredAndPaged(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	var ids []uuid.UUID
	for i := range 5 {
		id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Channel: "sms", Status: "FAILED", Attempts: 4, MaxAttempts: 4})
		exec(t, db, `UPDATE deliveries SET updated_at = now() - $2::int * interval '1 minute',
		             provider = 'msg91', last_error = 'http_503' WHERE id = $1`, id, 10-i)
		ids = append(ids, id) // ids[4] is the newest
	}
	pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Channel: "email", Status: "FAILED"})
	pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Channel: "sms", Status: "SENT"})

	page := must(st.DeadLetters(ctx, domain.ChannelSMS, nil, nil, 3))(t)
	if len(page) != 3 || page[0].ID != ids[4] || page[2].ID != ids[2] {
		t.Fatalf("first page = %v; want the three newest SMS failures", viewIDs(page))
	}
	if page[0].Provider != "msg91" || page[0].LastError != "http_503" || page[0].Attempts != 4 {
		t.Errorf("row = %+v; want provider, last error and attempts", page[0])
	}
	last := page[2]
	next := must(st.DeadLetters(ctx, domain.ChannelSMS, nil, &domain.DeliveryCursor{CreatedAt: last.UpdatedAt, ID: last.ID}, 3))(t)
	if len(next) != 2 || next[0].ID != ids[1] {
		t.Fatalf("second page = %v; want the two oldest", viewIDs(next))
	}

	since := time.Now().Add(-8*time.Minute - 30*time.Second) // after the 6, 7 and 8-minute-old rows
	if recent := must(st.DeadLetters(ctx, domain.ChannelSMS, &since, nil, 10))(t); len(recent) != 3 {
		t.Errorf("since 8.5 minutes ago: %d rows; want 3", len(recent))
	}
	if all := must(st.DeadLetters(ctx, "", nil, nil, 10))(t); len(all) != 6 {
		t.Errorf("every channel: %d rows; want 6", len(all))
	}
}

func viewIDs(vs []domain.DeliveryView) []uuid.UUID {
	out := make([]uuid.UUID, len(vs))
	for i, v := range vs {
		out[i] = v.ID
	}
	return out
}

func TestRedrive(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{
		Channel: "sms", Status: "FAILED", Attempts: 4, MaxAttempts: 4, NextAttemptAt: time.Now().Add(-time.Hour),
	})
	exec(t, db, `UPDATE deliveries SET last_error = 'max_attempts: http_503', enqueued_at = now() WHERE id = $1`, id)

	ref, err := st.Redrive(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if ref.ID != id || ref.Status != domain.StatusPending || !ref.Due || ref.Channel != domain.ChannelSMS {
		t.Errorf("ref = %+v; want PENDING, due, sms", ref)
	}
	var (
		attempts, maxAttempts, events int
		lastErr                       *string
		enqueued                      *time.Time
	)
	_ = db.QueryRow(ctx, `SELECT attempts, max_attempts, last_error, enqueued_at FROM deliveries WHERE id = $1`, id).
		Scan(&attempts, &maxAttempts, &lastErr, &enqueued)
	_ = db.QueryRow(ctx, `SELECT count(*) FROM delivery_events WHERE delivery_id = $1 AND type = 'redriven'`, id).Scan(&events)
	// attempts is the fencing token (A1): it keeps counting, and the limit grows.
	if attempts != 4 || maxAttempts != 8 || lastErr != nil || enqueued != nil || events != 1 {
		t.Errorf("row: attempts %d/%d, last_error %v, enqueued %v, %d events; want 4/8, NULL, NULL, 1",
			attempts, maxAttempts, lastErr, enqueued, events)
	}

	if _, err := st.Redrive(ctx, id); !errors.Is(err, domain.ErrConflict) {
		t.Errorf("redrive of a PENDING row: %v; want ErrConflict", err)
	}
	if _, err := st.Redrive(ctx, uuid.New()); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("redrive of a missing row: %v; want ErrNotFound", err)
	}
}
