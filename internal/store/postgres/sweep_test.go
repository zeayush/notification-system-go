package postgres_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
)

func refIDs(refs []domain.QueuedRef) map[uuid.UUID]domain.QueuedRef {
	out := make(map[uuid.UUID]domain.QueuedRef, len(refs))
	for _, r := range refs {
		out[r.ID] = r
	}
	return out
}

// The A2/A3 regression: a PENDING row due in 30 minutes, whether enqueued an
// hour ago or never, is not lost, just early. Neither R1 nor R5 may return it.
func TestSweepRules_NeverTouchAFutureRow(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	future := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NextAttemptAt: time.Now().Add(30 * time.Minute)})
	exec(t, db, `UPDATE deliveries SET enqueued_at = now() - interval '1 hour' WHERE id = $1`, future)
	neverQueued := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NextAttemptAt: time.Now().Add(30 * time.Minute)})

	r1, err := st.NeverEnqueued(ctx, 30*time.Second, 100)
	if err != nil {
		t.Fatal(err)
	}
	r5, err := st.Stale(ctx, 15*time.Minute, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{future, neverQueued} {
		if _, ok := refIDs(r1)[id]; ok {
			t.Errorf("R1 returned a row due in 30 minutes")
		}
		if _, ok := refIDs(r5)[id]; ok {
			t.Errorf("R5 returned a row due in 30 minutes")
		}
	}
}

func TestNeverEnqueued(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	lost := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NextAttemptAt: time.Now().Add(-time.Minute)})
	pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{}) // due now, just committed: inside the grace
	queued := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NextAttemptAt: time.Now().Add(-time.Minute)})
	exec(t, db, `UPDATE deliveries SET enqueued_at = now() WHERE id = $1`, queued)

	got := refIDs(must(st.NeverEnqueued(t.Context(), 30*time.Second, 100))(t))
	if _, ok := got[lost]; !ok || len(got) != 1 {
		t.Fatalf("R1 = %v; want only the lost row", got)
	}
	if r := got[lost]; !r.Due || r.Channel != domain.ChannelEmail || r.Priority != domain.PriorityHigh {
		t.Errorf("ref = %+v", r)
	}
}

func TestExpireLeases(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	dead := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SENDING", Attempts: 1})
	exec(t, db, `UPDATE deliveries SET locked_until = now() - interval '1 second', enqueued_at = now() WHERE id = $1`, dead)
	alive := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SENDING", Attempts: 1})
	exec(t, db, `UPDATE deliveries SET locked_until = now() + interval '1 minute' WHERE id = $1`, alive)

	got := refIDs(must(st.ExpireLeases(ctx, 100))(t))
	if _, ok := got[dead]; !ok || len(got) != 1 {
		t.Fatalf("R2 = %v; want only the dead lease", got)
	}
	var (
		status   string
		enqueued *time.Time
		events   int
	)
	_ = db.QueryRow(ctx, `SELECT status, enqueued_at FROM deliveries WHERE id = $1`, dead).Scan(&status, &enqueued)
	_ = db.QueryRow(ctx, `SELECT count(*) FROM delivery_events WHERE delivery_id = $1
	                       AND type = 'attempt_failed' AND meta->>'reason' = 'lease_expired'`, dead).Scan(&events)
	if status != "RETRY" || enqueued != nil || events != 1 {
		t.Errorf("dead row: %s, enqueued %v, %d events; want RETRY, NULL, 1", status, enqueued, events)
	}
	if s := pgtest.Status(t, db, alive); s != "SENDING" {
		t.Errorf("live lease: %s; want SENDING", s)
	}
}

func TestPromoteScheduled(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	soon := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SCHEDULED", NextAttemptAt: time.Now().Add(30 * time.Minute)})
	later := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SCHEDULED", NextAttemptAt: time.Now().Add(3 * time.Hour)})

	got := refIDs(must(st.PromoteScheduled(t.Context(), time.Hour, 100))(t))
	r, ok := got[soon]
	if !ok || len(got) != 1 {
		t.Fatalf("R3 = %v; want only the row within the horizon", got)
	}
	if r.Due || r.Status != domain.StatusPending {
		t.Errorf("promoted ref = %+v; want PENDING, not due", r)
	}
	if s := pgtest.Status(t, db, later); s != "SCHEDULED" {
		t.Errorf("row beyond the horizon: %s", s)
	}
}

// A scheduled row whose notification expired while it waited (the sweeper
// was down) is settled EXPIRED, with its event, and never queued.
func TestPromoteScheduled_ExpiredIsSettled(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	past := time.Now().Add(-time.Minute)
	nid := pgtest.InsertNotification(t, db, pgtest.NotificationRow{ExpiresAt: &past})
	expired := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{
		NotificationID: nid, Status: "SCHEDULED", NextAttemptAt: time.Now().Add(-2 * time.Minute),
	})
	fine := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SCHEDULED", NextAttemptAt: time.Now().Add(time.Minute)})

	got := refIDs(must(st.PromoteScheduled(ctx, time.Hour, 100))(t))
	if _, ok := got[fine]; !ok || len(got) != 1 {
		t.Fatalf("R3 = %v; want only the unexpired row", got)
	}
	var events int
	_ = db.QueryRow(ctx, `SELECT count(*) FROM delivery_events WHERE delivery_id = $1 AND type = 'expired'`, expired).Scan(&events)
	if s := pgtest.Status(t, db, expired); s != "EXPIRED" || events != 1 {
		t.Errorf("expired row: %s with %d expired events; want EXPIRED, 1", s, events)
	}
}

func TestActivePagePagesEveryRowOnce(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	nid := pgtest.InsertNotification(t, db, pgtest.NotificationRow{})
	want := map[uuid.UUID]bool{}
	for i := range 25 {
		status, at := "PENDING", time.Now().Add(-time.Duration(i)*time.Second)
		if i%3 == 0 {
			status, at = "RETRY", time.Now().Add(time.Duration(i)*time.Minute)
		}
		want[pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NotificationID: nid, Status: status, NextAttemptAt: at})] = true
	}
	pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NotificationID: nid, Status: "SENT"}) // not active

	seen := map[uuid.UUID]bool{}
	var after *domain.QueuedRef
	for {
		page := must(st.ActivePage(t.Context(), after, 7))(t)
		for _, r := range page {
			if seen[r.ID] {
				t.Fatalf("%s returned twice", r.ID)
			}
			seen[r.ID] = true
			if r.Due != r.NotBefore.Before(time.Now().Add(time.Second)) {
				t.Errorf("%s: due %v for %v", r.ID, r.Due, r.NotBefore)
			}
		}
		if len(page) < 7 {
			break
		}
		after = &page[len(page)-1]
	}
	if len(seen) != len(want) {
		t.Fatalf("paged %d rows; want %d", len(seen), len(want))
	}
}

func TestStale(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	lost := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NextAttemptAt: time.Now().Add(-time.Hour)})
	exec(t, db, `UPDATE deliveries SET enqueued_at = now() - interval '1 hour' WHERE id = $1`, lost)
	waiting := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NextAttemptAt: time.Now().Add(-time.Hour)})
	exec(t, db, `UPDATE deliveries SET enqueued_at = now() - interval '1 minute' WHERE id = $1`, waiting)

	got := refIDs(must(st.Stale(ctx, 15*time.Minute, 100))(t))
	if _, ok := got[lost]; !ok || len(got) != 1 {
		t.Fatalf("R5 = %v; want only the lost row", got)
	}
	// It bumped enqueued_at, so an immediate second pass returns nothing.
	if again := must(st.Stale(ctx, 15*time.Minute, 100))(t); len(again) != 0 {
		t.Errorf("second pass returned %d rows", len(again))
	}
}

// must turns (v, err) into a function that fails the test on err, so table
// helpers read in one line.
func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}
