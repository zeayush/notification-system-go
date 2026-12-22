package postgres_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/store/postgres"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
)

func delivery(notificationID uuid.UUID, userID string, ch domain.Channel) domain.Delivery {
	return domain.Delivery{
		ID: uuid.Must(uuid.NewV7()), NotificationID: notificationID, UserID: userID, Channel: ch,
		Priority: domain.PriorityHigh, Status: domain.StatusPending, MaxAttempts: 5, NextAttemptAt: time.Now(),
	}
}

func insertDeliveries(t *testing.T, st *postgres.Store, ds ...domain.Delivery) {
	t.Helper()
	if err := st.WithTx(t.Context(), func(tx *postgres.Tx) error {
		return tx.InsertDeliveries(t.Context(), ds)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestInsertDeliveries_OneCallNullableColumns(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	nid := pgtest.InsertNotification(t, db, pgtest.NotificationRow{})
	email := delivery(nid, "u1", domain.ChannelEmail)
	email.Address = "asha@example.com"
	sms := delivery(nid, "u1", domain.ChannelSMS)
	sms.Address = "+919812345678"
	sms.MaxAttempts = 4
	push := delivery(nid, "u1", domain.ChannelPush) // no address: NULL
	wa := delivery(nid, "u1", domain.ChannelWhatsApp)
	wa.Status, wa.SkipReason, wa.MaxAttempts = domain.StatusSkipped, domain.SkipUnsupportedChannel, 1

	insertDeliveries(t, st, email, sms, push, wa)

	rows, err := db.Query(t.Context(), `
		SELECT channel, address IS NULL, skip_reason IS NULL, max_attempts, enqueued_at IS NULL, attempts
		FROM deliveries WHERE notification_id = $1`, nid)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		addrNull, reasonNull, notEnqueued bool
		maxAttempts, attempts             int
	}
	got := map[string]row{}
	for rows.Next() {
		var ch string
		var r row
		if err := rows.Scan(&ch, &r.addrNull, &r.reasonNull, &r.maxAttempts, &r.notEnqueued, &r.attempts); err != nil {
			t.Fatal(err)
		}
		got[ch] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]row{
		"email":    {addrNull: false, reasonNull: true, notEnqueued: true, maxAttempts: 5},
		"sms":      {addrNull: false, reasonNull: true, notEnqueued: true, maxAttempts: 4},
		"push":     {addrNull: true, reasonNull: true, notEnqueued: true, maxAttempts: 5},
		"whatsapp": {addrNull: true, reasonNull: false, notEnqueued: true, maxAttempts: 1},
	}
	for ch, w := range want {
		if got[ch] != w {
			t.Errorf("%s: %+v; want %+v", ch, got[ch], w)
		}
	}
}

func TestInsertDeliveries_Empty(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	insertDeliveries(t, st) // no statement, no error
}

func recipientState(t *testing.T, st *postgres.Store, userID, category string) (domain.RecipientState, error) {
	t.Helper()
	var s domain.RecipientState
	err := st.WithTx(t.Context(), func(tx *postgres.Tx) error {
		var err error
		s, err = tx.RecipientState(t.Context(), userID, category)
		return err
	})
	return s, err
}

func TestRecipientState(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	uid := pgtest.InsertUser(t, db, pgtest.UserRow{Email: "asha@example.com", Phone: "+919812345678"})
	pgtest.InsertUser(t, db, pgtest.UserRow{}) // someone else's devices and overrides must not leak in
	if _, err := db.Exec(ctx, `
		INSERT INTO devices (id, user_id, platform, token, disabled_at) VALUES
		  (gen_random_uuid(), $1, 'android', 'tok-live', NULL),
		  (gen_random_uuid(), $1, 'ios', 'tok-dead', now())`, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `
		INSERT INTO user_preferences (user_id, category, channel, enabled) VALUES
		  ($1, 'marketing', 'sms', true), ($1, 'marketing', 'push', false)`, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `
		INSERT INTO suppressions (channel, address, reason) VALUES ('email', 'asha@example.com', 'invalid')`); err != nil {
		t.Fatal(err)
	}

	s, err := recipientState(t, st, uid, "marketing")
	if err != nil {
		t.Fatal(err)
	}
	if s.Email != "asha@example.com" || s.Phone != "+919812345678" || s.PhoneInvalid {
		t.Errorf("addresses = %q %q %v", s.Email, s.Phone, s.PhoneInvalid)
	}
	if s.ActiveDevices != 1 {
		t.Errorf("ActiveDevices = %d; want 1 (one is disabled)", s.ActiveDevices)
	}
	// sms: override true beats default false; push: override false beats
	// default true; email: the default.
	wantEnabled := map[domain.Channel]bool{domain.ChannelSMS: true, domain.ChannelPush: false, domain.ChannelEmail: true}
	for ch, want := range wantEnabled {
		if got, ok := s.Enabled[ch]; !ok || got != want {
			t.Errorf("Enabled[%s] = %v (present %v); want %v", ch, got, ok, want)
		}
	}
	if !s.Suppressed[domain.ChannelEmail] || s.Suppressed[domain.ChannelSMS] {
		t.Errorf("Suppressed = %v; want email only", s.Suppressed)
	}
}

func TestRecipientState_UserWithoutContactData(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	uid := pgtest.InsertUser(t, db, pgtest.UserRow{})
	s, err := recipientState(t, st, uid, "transactional")
	if err != nil {
		t.Fatal(err)
	}
	if s.Email != "" || s.Phone != "" || s.ActiveDevices != 0 || s.Suppressed[domain.ChannelEmail] {
		t.Errorf("state = %+v", s)
	}
	if len(s.Enabled) != 3 {
		t.Errorf("Enabled = %v; want the three transactional defaults", s.Enabled)
	}
}

func TestRecipientState_UnknownUserIsNotFound(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	if _, err := recipientState(t, st, "nobody", "transactional"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v; want ErrNotFound", err)
	}
}

// internal/prefs treats a channel missing from RecipientState.Enabled as
// disabled. That is only right if the reference data defines every pair.
func TestCategoryDefaultsCoverEveryDeliverableChannel(t *testing.T) {
	t.Parallel()
	_, db := newStore(t)
	var missing int
	err := db.QueryRow(t.Context(), `
		SELECT count(*) FROM categories c CROSS JOIN unnest($1::text[]) AS ch(channel)
		WHERE NOT EXISTS (SELECT 1 FROM category_defaults d WHERE d.category = c.name AND d.channel = ch.channel)`,
		[]string{"push", "email", "sms"}).Scan(&missing)
	if err != nil {
		t.Fatal(err)
	}
	if missing != 0 {
		t.Fatalf("%d (category, channel) pairs have no default", missing)
	}
}

func enqueuedAt(t *testing.T, db *pgxpool.Pool, id uuid.UUID) *time.Time {
	t.Helper()
	var at *time.Time
	if err := db.QueryRow(t.Context(), `SELECT enqueued_at FROM deliveries WHERE id = $1`, id).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

func TestMarkEnqueued_KeepsTheFirstTimestamp(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	a := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{})
	b := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{})
	past := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	if _, err := db.Exec(t.Context(), `UPDATE deliveries SET enqueued_at = $2 WHERE id = $1`, a, past); err != nil {
		t.Fatal(err)
	}

	if err := st.MarkEnqueued(t.Context(), []uuid.UUID{a, b}); err != nil {
		t.Fatal(err)
	}
	if got := enqueuedAt(t, db, a); got == nil || !got.Equal(past) {
		t.Errorf("a.enqueued_at = %v; want unchanged %v", got, past)
	}
	if got := enqueuedAt(t, db, b); got == nil {
		t.Error("b.enqueued_at not set")
	}
	if err := st.MarkEnqueued(t.Context(), nil); err != nil {
		t.Errorf("empty: %v", err)
	}
}

func TestUserDeliveries_PagesNewestFirstAndFiltersByClient(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	mine := pgtest.InsertClient(t, db, pgtest.ClientRow{})
	theirs := pgtest.InsertClient(t, db, pgtest.ClientRow{})
	base := time.Now().Add(-time.Hour)
	insertAt := func(client uuid.UUID, offset time.Duration) uuid.UUID {
		nid := pgtest.InsertNotification(t, db, pgtest.NotificationRow{ClientID: client})
		id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NotificationID: nid, UserID: "guest_42"})
		if _, err := db.Exec(ctx, `UPDATE deliveries SET created_at = $2 WHERE id = $1`, id, base.Add(offset)); err != nil {
			t.Fatal(err)
		}
		return id
	}

	// Five of mine, a second apart, and one of theirs in the middle.
	var want []uuid.UUID // newest first
	for i := range 5 {
		want = append([]uuid.UUID{insertAt(mine, time.Duration(i)*time.Second)}, want...)
	}
	insertAt(theirs, 2500*time.Millisecond)

	var got []uuid.UUID
	var cursor *domain.DeliveryCursor
	for {
		page, err := st.UserDeliveries(ctx, "guest_42", &mine, cursor, 2)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range page {
			got = append(got, d.ID)
		}
		if len(page) < 2 {
			break
		}
		last := page[len(page)-1]
		cursor = &domain.DeliveryCursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}
	if len(got) != len(want) {
		t.Fatalf("got %d deliveries %v; want %d %v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order: got %v; want %v", got, want)
		}
	}

	all, err := st.UserDeliveries(ctx, "guest_42", nil, nil, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 6 {
		t.Errorf("admin sees %d; want 6 (both clients)", len(all))
	}
	none, err := st.UserDeliveries(ctx, "nobody", nil, nil, 50)
	if err != nil || none == nil || len(none) != 0 {
		t.Errorf("unknown user: %v, %v; want an empty, non-nil page", none, err)
	}
}
