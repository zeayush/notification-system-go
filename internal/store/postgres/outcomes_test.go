package postgres_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
)

// The A1 regression test: a worker whose lease expired and whose row was
// claimed again can't overwrite the newer attempt.
func TestApplyOutcomes_StaleAttemptIsFenced(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{})

	first := claimIDs(t, st, id)[id] // attempt 1
	exec(t, db, `UPDATE deliveries SET locked_until = now() - interval '1 second' WHERE id = $1`, id)
	second := claimIDs(t, st, id)[id] // attempt 2
	if first.Attempts != 1 || second.Attempts != 2 {
		t.Fatalf("attempts %d then %d; want 1 then 2", first.Attempts, second.Attempts)
	}

	// Attempt 1 wakes up and reports a retry.
	stale := domain.Outcome{
		DeliveryID: id, Attempt: 1, Next: domain.StatusRetry, NextAttemptAt: time.Now().Add(time.Minute),
		LastError: "timeout", Events: []domain.Event{{Type: domain.EventAttemptFailed, Provider: "sink"}},
	}
	applied, err := st.ApplyOutcomes(ctx, []domain.Outcome{stale})
	if err != nil || len(applied) != 0 {
		t.Fatalf("stale outcome: applied %v, %v; want none", applied, err)
	}
	if s := pgtest.Status(t, db, id); s != "SENDING" {
		t.Fatalf("status = %s after a stale outcome; want SENDING", s)
	}
	var meta string
	if err := db.QueryRow(ctx, `SELECT meta->>'type' FROM delivery_events WHERE delivery_id = $1 AND type = 'stale_outcome'`, id).
		Scan(&meta); err != nil || meta != "attempt_failed" {
		t.Fatalf("stale_outcome event: %q, %v", meta, err)
	}

	// Attempt 2 succeeds.
	sent := domain.Outcome{
		DeliveryID: id, Attempt: 2, Next: domain.StatusSent, Provider: "sink", ProviderMsgID: "m-2",
		Events: []domain.Event{{Type: domain.EventSent, Provider: "sink"}},
	}
	if applied, err = st.ApplyOutcomes(ctx, []domain.Outcome{sent}); err != nil || len(applied) != 1 {
		t.Fatalf("current outcome: applied %v, %v", applied, err)
	}
	var (
		status, msgID string
		sentAt        *time.Time
		locked        *time.Time
	)
	if err := db.QueryRow(ctx, `SELECT status, provider_msg_id, sent_at, locked_until FROM deliveries WHERE id = $1`, id).
		Scan(&status, &msgID, &sentAt, &locked); err != nil {
		t.Fatal(err)
	}
	if status != "SENT" || msgID != "m-2" || sentAt == nil || locked != nil {
		t.Errorf("row = %s %s sent_at %v lease %v", status, msgID, sentAt, locked)
	}
}

func TestApplyOutcomes_RetryTokensAndSuppression(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	uid := pgtest.InsertUser(t, db, pgtest.UserRow{})
	exec(t, db, `INSERT INTO devices (id, user_id, platform, token) VALUES (gen_random_uuid(), $1, 'android', 'tok-dead')`, uid)
	retry := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{})
	bounce := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Channel: "email", Address: "gone@example.com"})
	push := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Channel: "push", UserID: uid})
	claimIDs(t, st, retry, bounce, push)

	next := time.Now().Add(5 * time.Minute).UTC().Truncate(time.Microsecond)
	_, err := st.ApplyOutcomes(ctx, []domain.Outcome{
		{DeliveryID: retry, Attempt: 1, Next: domain.StatusRetry, NextAttemptAt: next, LastError: "http_503"},
		{DeliveryID: bounce, Attempt: 1, Next: domain.StatusFailed, Suppress: true, LastError: "smtp_550"},
		{DeliveryID: push, Attempt: 1, Next: domain.StatusFailed, DisableTokens: []string{"tok-dead"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	var (
		at       time.Time
		enqueued *time.Time
		lastErr  string
	)
	if err := db.QueryRow(ctx, `SELECT next_attempt_at, enqueued_at, last_error FROM deliveries WHERE id = $1`, retry).
		Scan(&at, &enqueued, &lastErr); err != nil {
		t.Fatal(err)
	}
	if !at.Equal(next) || enqueued == nil || lastErr != "http_503" {
		t.Errorf("retry row: next %v enqueued %v err %q; want %v, set (A6), http_503", at, enqueued, lastErr, next)
	}
	var suppressed, disabled int
	_ = db.QueryRow(ctx, `SELECT count(*) FROM suppressions WHERE channel = 'email' AND address = 'gone@example.com'`).Scan(&suppressed)
	_ = db.QueryRow(ctx, `SELECT count(*) FROM devices WHERE token = 'tok-dead' AND disabled_at IS NOT NULL`).Scan(&disabled)
	if suppressed != 1 || disabled != 1 {
		t.Errorf("suppressed %d, disabled %d; want 1 and 1", suppressed, disabled)
	}
}

func TestApplyOutcomes_RejectsDuplicateIDs(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	id := uuid.Must(uuid.NewV7())
	o := domain.Outcome{DeliveryID: id, Attempt: 1, Next: domain.StatusSent}
	if _, err := st.ApplyOutcomes(t.Context(), []domain.Outcome{o, o}); err == nil {
		t.Fatal("a batch with one delivery twice was accepted")
	}
}

func TestApplyOutcomes_LargeBatch(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	nid := pgtest.InsertNotification(t, db, pgtest.NotificationRow{})
	outs := make([]domain.Outcome, 500)
	ids := make([]uuid.UUID, 500)
	for i := range outs {
		ids[i] = pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NotificationID: nid})
	}
	claimIDs(t, st, ids...)
	for i, id := range ids {
		outs[i] = domain.Outcome{
			DeliveryID: id, Attempt: 1, Next: domain.StatusSent, Provider: "sink",
			Events: []domain.Event{{Type: domain.EventSent, Provider: "sink", Meta: map[string]any{"n": i}}},
		}
	}
	applied, err := st.ApplyOutcomes(t.Context(), outs)
	if err != nil || len(applied) != 500 {
		t.Fatalf("applied %d, %v; want 500", len(applied), err)
	}
	var events int
	_ = db.QueryRow(t.Context(), `SELECT count(*) FROM delivery_events WHERE type = 'sent'`).Scan(&events)
	if events != 500 {
		t.Errorf("%d events; want 500", events)
	}
}
