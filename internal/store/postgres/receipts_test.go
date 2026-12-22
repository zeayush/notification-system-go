package postgres_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
)

func eventCount(t *testing.T, db *pgxpool.Pool, id uuid.UUID, typ domain.EventType) int {
	t.Helper()
	var n int
	if err := db.QueryRow(t.Context(), `SELECT count(*) FROM delivery_events WHERE delivery_id = $1 AND type = $2`,
		id, string(typ)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAdvance_MovesForwardInOrder(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SENT"})

	steps := []struct {
		to  domain.Status
		typ domain.EventType
	}{
		{domain.StatusDelivered, domain.EventDelivered},
		{domain.StatusOpened, domain.EventOpened},
		{domain.StatusClicked, domain.EventClicked},
	}
	for _, s := range steps {
		got, err := st.AdvanceByID(ctx, id, s.to, domain.Event{Type: s.typ, Provider: "smtp"})
		if err != nil || got != domain.Moved {
			t.Fatalf("→ %s: %v, %v; want Moved", s.to, got, err)
		}
		if now := pgtest.Status(t, db, id); now != string(s.to) {
			t.Fatalf("status = %s; want %s", now, s.to)
		}
	}
	// A second click is recorded but moves nothing.
	got, err := st.AdvanceByID(ctx, id, domain.StatusClicked, domain.Event{Type: domain.EventClicked})
	if err != nil || got != domain.NotAhead {
		t.Fatalf("second click: %v, %v; want NotAhead", got, err)
	}
	if n := eventCount(t, db, id, domain.EventClicked); n != 2 {
		t.Errorf("%d click events; want 2", n)
	}
}

// Receipts arrive out of order: a click before the open. The click back-fills
// opened_at and delivered_at; the late open is recorded and moves nothing.
func TestAdvance_OutOfOrderBackfills(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SENT"})

	if got, err := st.AdvanceByID(ctx, id, domain.StatusClicked, domain.Event{Type: domain.EventClicked}); err != nil || got != domain.Moved {
		t.Fatalf("click: %v, %v", got, err)
	}
	if got, err := st.AdvanceByID(ctx, id, domain.StatusOpened, domain.Event{Type: domain.EventOpened}); err != nil || got != domain.NotAhead {
		t.Fatalf("late open: %v, %v; want NotAhead", got, err)
	}
	var delivered, opened, clicked *time.Time
	if err := db.QueryRow(ctx, `SELECT delivered_at, opened_at, clicked_at FROM deliveries WHERE id = $1`, id).
		Scan(&delivered, &opened, &clicked); err != nil {
		t.Fatal(err)
	}
	if delivered == nil || opened == nil || clicked == nil {
		t.Errorf("timestamps delivered %v opened %v clicked %v; want all set", delivered, opened, clicked)
	}
	if s := pgtest.Status(t, db, id); s != "CLICKED" {
		t.Errorf("status = %s; want CLICKED", s)
	}
	if n := eventCount(t, db, id, domain.EventOpened); n != 1 {
		t.Errorf("%d open events; want 1 (the late open is still recorded)", n)
	}
}

// A22: a receipt for a row a worker still owns must not move it, or the
// worker's outcome would overwrite the receipt's state.
func TestAdvance_RowsAWorkerOwnsAreNotYetSent(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	for _, s := range []string{"PENDING", "SENDING", "RETRY", "SCHEDULED"} {
		id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: s})
		got, err := st.AdvanceByID(t.Context(), id, domain.StatusOpened, domain.Event{Type: domain.EventOpened})
		if err != nil || got != domain.NotYetSent {
			t.Errorf("%s: %v, %v; want NotYetSent", s, got, err)
		}
		if after := pgtest.Status(t, db, id); after != s {
			t.Errorf("%s moved to %s", s, after)
		}
	}
}

func TestAdvance_FailedOnlyFromSent(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	cases := []struct {
		from string
		want domain.Advance
	}{
		{"SENT", domain.Moved},
		{"DELIVERED", domain.NotAhead},
		{"OPENED", domain.NotAhead},
	}
	for _, c := range cases {
		id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: c.from})
		got, err := st.AdvanceByID(t.Context(), id, domain.StatusFailed, domain.Event{Type: domain.EventFailed})
		if err != nil || got != c.want {
			t.Errorf("FAILED from %s: %v, %v; want %v", c.from, got, err, c.want)
		}
	}
}

func TestAdvance_SettledRowsNeverMove(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	for _, s := range []string{"FAILED", "SKIPPED", "EXPIRED", "CANCELLED"} {
		id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: s})
		got, err := st.AdvanceByID(t.Context(), id, domain.StatusClicked, domain.Event{Type: domain.EventClicked})
		if err != nil || got != domain.NotAhead {
			t.Errorf("%s: %v, %v; want NotAhead", s, got, err)
		}
		if after := pgtest.Status(t, db, id); after != s {
			t.Errorf("%s moved to %s", s, after)
		}
	}
}

func TestAdvance_UnknownDeliveryIsNotFoundAndRecordsNothing(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	id := uuid.Must(uuid.NewV7())
	got, err := st.AdvanceByID(t.Context(), id, domain.StatusOpened, domain.Event{Type: domain.EventOpened})
	if err != nil || got != domain.NotFound {
		t.Fatalf("%v, %v; want NotFound", got, err)
	}
	if n := eventCount(t, db, id, domain.EventOpened); n != 0 {
		t.Errorf("%d events for a missing delivery", n)
	}
}

func TestAdvanceByProviderMsg(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SENT", Channel: "sms"})
	msgID := "msg-" + id.String()
	exec(t, db, `UPDATE deliveries SET provider = 'twilio', provider_msg_id = $2 WHERE id = $1`, id, msgID)

	got, err := st.AdvanceByProviderMsg(t.Context(), "twilio", msgID, domain.StatusDelivered,
		domain.Event{Type: domain.EventDelivered, Provider: "twilio"})
	if err != nil || got != domain.Moved {
		t.Fatalf("%v, %v; want Moved", got, err)
	}
	if n := eventCount(t, db, id, domain.EventDelivered); n != 1 {
		t.Errorf("%d delivered events; want 1", n)
	}
	// Same message ID, other provider: not this delivery.
	if got, err := st.AdvanceByProviderMsg(t.Context(), "vonage", msgID, domain.StatusDelivered,
		domain.Event{Type: domain.EventDelivered}); err != nil || got != domain.NotFound {
		t.Errorf("other provider: %v, %v; want NotFound", got, err)
	}
}

func TestPark(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	id := uuid.Must(uuid.NewV7())
	at := time.Now().UTC().Truncate(time.Millisecond)
	err := st.Park(t.Context(), domain.PendingReceipt{
		Provider: "tracking", DeliveryID: id, To: domain.StatusOpened,
		Event:   domain.Event{Type: domain.EventOpened, Meta: map[string]any{"ua": "x"}, At: at},
		Payload: json.RawMessage(`{"k":1}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var (
		event   string
		payload []byte
		msgID   *string
	)
	if err := db.QueryRow(t.Context(), `SELECT event, payload, provider_msg_id FROM pending_receipts WHERE delivery_id = $1`, id).
		Scan(&event, &payload, &msgID); err != nil {
		t.Fatal(err)
	}
	var p struct {
		To   string         `json:"to"`
		Meta map[string]any `json:"meta"`
		At   time.Time      `json:"at"`
		Raw  map[string]int `json:"raw"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		t.Fatal(err)
	}
	if event != "opened" || msgID != nil || p.To != "OPENED" || p.Meta["ua"] != "x" || !p.At.Equal(at) || p.Raw["k"] != 1 {
		t.Errorf("parked %s %v %+v", event, msgID, p)
	}

	var verr *domain.ValidationError
	if err := st.Park(t.Context(), domain.PendingReceipt{Provider: "x", Event: domain.Event{Type: domain.EventOpened}}); !errors.As(err, &verr) {
		t.Errorf("no IDs: %v; want a ValidationError", err)
	}
}

func TestUnsubscribe_IsIdempotent(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	user := pgtest.InsertUser(t, db, pgtest.UserRow{Email: "a@example.com"})
	id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{UserID: user, Status: "OPENED"})

	for range 2 {
		if err := st.Unsubscribe(ctx, id, domain.Event{Type: domain.EventUnsubscribed}); err != nil {
			t.Fatal(err)
		}
	}
	var (
		rows    int
		enabled bool
	)
	if err := db.QueryRow(ctx, `
		SELECT count(*), bool_or(enabled) FROM user_preferences
		 WHERE user_id = $1 AND category = 'transactional' AND channel = 'email'`, user).Scan(&rows, &enabled); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || enabled {
		t.Errorf("%d preference rows, enabled %v; want 1 disabled", rows, enabled)
	}
	if n := eventCount(t, db, id, domain.EventUnsubscribed); n != 2 {
		t.Errorf("%d unsubscribed events; want 2", n)
	}
	// Unsubscribing doesn't change the delivery's status.
	if s := pgtest.Status(t, db, id); s != "OPENED" {
		t.Errorf("status = %s; want OPENED", s)
	}
}

func TestUnsubscribe_MandatoryCategoryIsRefused(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	user := pgtest.InsertUser(t, db, pgtest.UserRow{})
	nid := pgtest.InsertNotification(t, db, pgtest.NotificationRow{})
	exec(t, db, `UPDATE notifications SET category = 'security' WHERE id = $1`, nid)
	id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NotificationID: nid, UserID: user, Status: "SENT"})

	var verr *domain.ValidationError
	if err := st.Unsubscribe(t.Context(), id, domain.Event{Type: domain.EventUnsubscribed}); !errors.As(err, &verr) {
		t.Fatalf("%v; want a ValidationError", err)
	}
	if n := eventCount(t, db, id, domain.EventUnsubscribed); n != 0 {
		t.Errorf("%d events after a refused unsubscribe", n)
	}
}

func TestUnsubscribe_DeletedUserStillRecordsTheEvent(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SENT"}) // no users row
	if err := st.Unsubscribe(t.Context(), id, domain.Event{Type: domain.EventUnsubscribed}); err != nil {
		t.Fatal(err)
	}
	if n := eventCount(t, db, id, domain.EventUnsubscribed); n != 1 {
		t.Errorf("%d events; want 1", n)
	}
}

func TestUnsubscribe_UnknownDeliveryIsNotFound(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	err := st.Unsubscribe(t.Context(), uuid.Must(uuid.NewV7()), domain.Event{Type: domain.EventUnsubscribed})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("%v; want ErrNotFound", err)
	}
}
