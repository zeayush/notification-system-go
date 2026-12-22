package postgres_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/store/postgres"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
)

// newNotification returns a transactional notification whose client and
// template exist.
func newNotification(t *testing.T, db *pgxpool.Pool, key string) *domain.Notification {
	t.Helper()
	return &domain.Notification{
		ID:              uuid.Must(uuid.NewV7()),
		ClientID:        pgtest.InsertClient(t, db, pgtest.ClientRow{}),
		Type:            domain.NotificationTransactional,
		IdempotencyKey:  key,
		RequestHash:     sha256.Sum256([]byte(key)),
		TemplateKey:     pgtest.InsertTemplate(t, db, "", ""),
		TemplateVersion: 1,
		Category:        "transactional",
		Priority:        domain.PriorityHigh,
		Status:          domain.NotificationDispatched,
	}
}

// accept inserts n and its response in one transaction, as dispatch does.
func accept(t *testing.T, st *postgres.Store, n *domain.Notification, body []byte) (bool, domain.IdempotencyRecord) {
	t.Helper()
	var (
		inserted bool
		rec      domain.IdempotencyRecord
	)
	err := st.WithTx(t.Context(), func(tx *postgres.Tx) error {
		var err error
		inserted, rec, err = tx.InsertNotification(t.Context(), n)
		if err != nil || !inserted {
			return err
		}
		return tx.SaveResponse(t.Context(), n.ID, body)
	})
	if err != nil {
		t.Fatal(err)
	}
	return inserted, rec
}

func TestInsertNotification_ConflictReturnsTheStoredRecord(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	first := newNotification(t, db, "k1")
	// Deliberately odd spacing and key order: the replay must be these bytes,
	// not a re-encoding of them (A8).
	body := []byte(`{"id":"x",  "deliveries":[{"status":"PENDING","channel":"email"}]}`)

	if inserted, _ := accept(t, st, first, body); !inserted {
		t.Fatal("first insert reported a conflict")
	}
	if first.CreatedAt.IsZero() {
		t.Error("CreatedAt not set from RETURNING")
	}

	second := *first
	second.ID = uuid.Must(uuid.NewV7())
	second.RequestHash = sha256.Sum256([]byte("other body"))
	inserted, rec := accept(t, st, &second, []byte(`{}`))
	if inserted {
		t.Fatal("second insert with the same key succeeded")
	}
	if rec.RequestHash != first.RequestHash || !bytes.Equal(rec.Response, body) {
		t.Errorf("conflict record = %x %q; want the first request's hash and body", rec.RequestHash, rec.Response)
	}

	found, ok, err := st.FindByIdempotencyKey(t.Context(), first.ClientID, "k1")
	if err != nil || !ok {
		t.Fatalf("FindByIdempotencyKey = %v, %v", ok, err)
	}
	if !bytes.Equal(found.Response, body) {
		t.Errorf("stored response = %q; want %q byte for byte", found.Response, body)
	}

	var n int
	if err := db.QueryRow(t.Context(), `SELECT count(*) FROM notifications`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("%d notifications; want 1", n)
	}
}

func TestFindByIdempotencyKey_IsPerClient(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	n := newNotification(t, db, "shared-key")
	accept(t, st, n, []byte(`{}`))

	other := pgtest.InsertClient(t, db, pgtest.ClientRow{})
	if _, ok, err := st.FindByIdempotencyKey(t.Context(), other, "shared-key"); err != nil || ok {
		t.Fatalf("another client's key found: %v, %v", ok, err)
	}
	if _, ok, err := st.FindByIdempotencyKey(t.Context(), n.ClientID, "missing"); err != nil || ok {
		t.Fatalf("missing key found: %v, %v", ok, err)
	}
}

func TestInsertNotification_NilChannelsAndDataDefaults(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	n := newNotification(t, db, "k")
	accept(t, st, n, []byte(`{}`))

	var (
		channelsNull bool
		data         string
	)
	err := db.QueryRow(t.Context(), `SELECT channels IS NULL, data::text FROM notifications WHERE id = $1`, n.ID).
		Scan(&channelsNull, &data)
	if err != nil {
		t.Fatal(err)
	}
	if !channelsNull || data != "{}" {
		t.Errorf("channels null = %v, data = %s; want NULL and {}", channelsNull, data)
	}
}

func TestGetNotification_Tenancy(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	n := newNotification(t, db, "k")
	n.Channels = []domain.Channel{domain.ChannelEmail, domain.ChannelWhatsApp}
	sendAt := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	n.SendAt = &sendAt
	accept(t, st, n, []byte(`{}`))

	got, err := st.GetNotification(t.Context(), n.ID, &n.ClientID)
	if err != nil {
		t.Fatal(err)
	}
	if got.TemplateKey != n.TemplateKey || len(got.Channels) != 2 || got.SendAt == nil || !got.SendAt.Equal(sendAt) ||
		got.Status != domain.NotificationDispatched || got.Type != domain.NotificationTransactional {
		t.Errorf("got %+v", got)
	}

	if _, err := st.GetNotification(t.Context(), n.ID, nil); err != nil {
		t.Errorf("admin (nil client): %v", err)
	}
	other := pgtest.InsertClient(t, db, pgtest.ClientRow{})
	if _, err := st.GetNotification(t.Context(), n.ID, &other); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("other client: err = %v; want ErrNotFound (A13)", err)
	}
}

func TestNotificationTimeline(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	n := newNotification(t, db, "k")
	now := time.Now()
	email := domain.Delivery{
		ID: uuid.Must(uuid.NewV7()), NotificationID: n.ID, UserID: "guest_42", Channel: domain.ChannelEmail,
		Priority: domain.PriorityHigh, Status: domain.StatusPending, Address: "asha@example.com",
		MaxAttempts: 8, NextAttemptAt: now,
	}
	wa := domain.Delivery{
		ID: uuid.Must(uuid.NewV7()), NotificationID: n.ID, UserID: "guest_42", Channel: domain.ChannelWhatsApp,
		Priority: domain.PriorityHigh, Status: domain.StatusSkipped, SkipReason: domain.SkipUnsupportedChannel,
		MaxAttempts: 1, NextAttemptAt: now,
	}
	err := st.WithTx(t.Context(), func(tx *postgres.Tx) error {
		if _, _, err := tx.InsertNotification(t.Context(), n); err != nil {
			return err
		}
		return tx.InsertDeliveries(t.Context(), []domain.Delivery{email, wa})
	})
	if err != nil {
		t.Fatal(err)
	}
	// Inserted out of time order, to prove the timeline sorts by at.
	if _, err := db.Exec(t.Context(), `
		INSERT INTO delivery_events (delivery_id, type, provider, meta, at) VALUES
		  ($1, 'delivered', 'sink', '{}', now()),
		  ($1, 'sent', 'sink', '{"segments": 1}', now() - interval '1 second')`, email.ID); err != nil {
		t.Fatal(err)
	}

	views, err := st.NotificationTimeline(t.Context(), n.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 2 {
		t.Fatalf("%d deliveries; want 2", len(views))
	}
	byChannel := map[domain.Channel]domain.DeliveryView{}
	for _, v := range views {
		byChannel[v.Channel] = v
	}
	e := byChannel[domain.ChannelEmail]
	if len(e.Events) != 2 || e.Events[0].Type != domain.EventSent || e.Events[1].Type != domain.EventDelivered {
		t.Fatalf("email events = %+v; want sent, delivered", e.Events)
	}
	if e.Events[0].Provider != "sink" || e.Events[0].Meta["segments"] != float64(1) || e.Events[0].DeliveryID != email.ID {
		t.Errorf("event = %+v", e.Events[0])
	}
	if e.Address != "asha@example.com" || e.Status != domain.StatusPending {
		t.Errorf("email delivery = %+v", e.Delivery)
	}
	w := byChannel[domain.ChannelWhatsApp]
	if w.SkipReason != domain.SkipUnsupportedChannel || len(w.Events) != 0 || w.Events == nil {
		t.Errorf("whatsapp delivery = %+v; want skipped with an empty, non-nil event list", w)
	}
}
