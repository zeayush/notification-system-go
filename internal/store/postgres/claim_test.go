package postgres_test

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/store/postgres"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
)

const (
	testLease = time.Minute
	testSkew  = 2 * time.Second
)

// exec runs a fixture statement; tests shape rows with raw SQL, never with
// the store methods under test.
func exec(t *testing.T, db *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func claimIDs(t *testing.T, st *postgres.Store, ids ...uuid.UUID) map[uuid.UUID]domain.ClaimedDelivery {
	t.Helper()
	got, err := st.ClaimBatch(t.Context(), ids, testLease, testSkew)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[uuid.UUID]domain.ClaimedDelivery, len(got))
	for _, d := range got {
		out[d.ID] = d
	}
	return out
}

func TestClaim_EachRowOnceUnderConcurrency(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	nid := pgtest.InsertNotification(t, db, pgtest.NotificationRow{})
	ids := make([]uuid.UUID, 100)
	for i := range ids {
		ids[i] = pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NotificationID: nid})
	}

	var (
		mu    sync.Mutex
		count = map[uuid.UUID]int{}
		wg    sync.WaitGroup
	)
	for range 20 {
		wg.Go(func() {
			got, err := st.ClaimBatch(t.Context(), ids, testLease, testSkew)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, d := range got {
				count[d.ID]++
			}
		})
	}
	wg.Wait()
	if len(count) != len(ids) {
		t.Fatalf("%d of %d rows claimed", len(count), len(ids))
	}
	for id, n := range count {
		if n != 1 {
			t.Errorf("%s claimed %d times", id, n)
		}
	}
}

func TestClaim_OnlyDueRows(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	future := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NextAttemptAt: time.Now().Add(time.Minute)})
	withinSkew := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "RETRY", NextAttemptAt: time.Now().Add(time.Second)})
	got := claimIDs(t, st, future, withinSkew)
	if _, ok := got[future]; ok {
		t.Error("a row due in a minute was claimed (A2)")
	}
	if _, ok := got[withinSkew]; !ok {
		t.Error("a row due within the skew was not claimed (A11)")
	}
}

func TestClaim_Leases(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	live := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SENDING", Attempts: 1})
	exec(t, db, `UPDATE deliveries SET locked_until = now() + interval '1 minute' WHERE id = $1`, live)
	expired := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: "SENDING", Attempts: 1})
	exec(t, db, `UPDATE deliveries SET locked_until = now() - interval '1 second' WHERE id = $1`, expired)

	got := claimIDs(t, st, live, expired)
	if _, ok := got[live]; ok {
		t.Error("a row with a live lease was claimed")
	}
	d, ok := got[expired]
	if !ok {
		t.Fatal("a row with an expired lease was not claimed")
	}
	if d.Attempts != 2 || d.Status != domain.StatusSending || d.LockedUntil == nil || !d.LockedUntil.After(time.Now()) {
		t.Errorf("claimed = attempts %d, status %s, lease %v; want 2, SENDING, a new lease", d.Attempts, d.Status, d.LockedUntil)
	}
}

func TestClaim_SettledAndScheduledRowsAreNotClaimed(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	var ids []uuid.UUID
	for _, s := range []string{"SCHEDULED", "SENT", "DELIVERED", "FAILED", "SKIPPED", "EXPIRED", "CANCELLED"} {
		ids = append(ids, pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: s}))
	}
	ids = append(ids, uuid.Must(uuid.NewV7())) // no such row
	if got := claimIDs(t, st, ids...); len(got) != 0 {
		t.Fatalf("claimed %d rows; want none", len(got))
	}
}

func TestClaim_LoadsEverythingASendNeeds(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	uid := pgtest.InsertUser(t, db, pgtest.UserRow{Name: "Asha", Email: "asha@example.com"})
	nid := pgtest.InsertNotification(t, db, pgtest.NotificationRow{})
	exec(t, db, `UPDATE notifications SET data = '{"amount_paise": 845000, "id": "R1"}',
	              expires_at = now() + interval '1 hour' WHERE id = $1`, nid)
	exec(t, db, `INSERT INTO devices (id, user_id, platform, token, disabled_at) VALUES
	               (gen_random_uuid(), $1, 'android', 'live', NULL), (gen_random_uuid(), $1, 'ios', 'dead', now())`, uid)
	exec(t, db, `INSERT INTO user_preferences (user_id, category, channel, enabled) VALUES ($1, 'transactional', 'sms', false)`, uid)
	exec(t, db, `INSERT INTO suppressions (channel, address, reason) VALUES ('email', 'asha@example.com', 'invalid')`)

	push := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NotificationID: nid, UserID: uid, Channel: "push"})
	email := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NotificationID: nid, UserID: uid, Channel: "email", Address: "asha@example.com"})
	sms := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NotificationID: nid, UserID: uid, Channel: "sms", Address: "+919812345678"})
	gone := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NotificationID: nid, UserID: "deleted_user", Channel: "email"})

	got := claimIDs(t, st, push, email, sms, gone)
	if len(got) != 4 {
		t.Fatalf("claimed %d; want 4", len(got))
	}

	p := got[push]
	if p.User == nil || p.User.Name != "Asha" || p.TemplateVersion != 1 || p.Category != "transactional" || p.ExpiresAt == nil {
		t.Errorf("push = %+v", p)
	}
	if len(p.Devices) != 1 || p.Devices[0].Token != "live" || !p.Allowed || p.Suppressed {
		t.Errorf("push devices/allowed = %+v %v %v; want only the live device, allowed", p.Devices, p.Allowed, p.Suppressed)
	}
	if n, ok := p.Data["amount_paise"].(json.Number); !ok || n.String() != "845000" {
		t.Errorf("data amount = %#v; want json.Number", p.Data["amount_paise"])
	}

	if e := got[email]; !e.Suppressed || !e.Allowed || len(e.Devices) != 0 || e.Address != "asha@example.com" {
		t.Errorf("email = suppressed %v allowed %v devices %d address %q", e.Suppressed, e.Allowed, len(e.Devices), e.Address)
	}
	if s := got[sms]; s.Allowed {
		t.Error("sms allowed despite the opt-out override")
	}
	if g := got[gone]; g.User != nil {
		t.Errorf("deleted user loaded as %+v", g.User)
	}
}

func TestClaim_MandatoryCategoryIgnoresOptOut(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	uid := pgtest.InsertUser(t, db, pgtest.UserRow{})
	nid := pgtest.InsertNotification(t, db, pgtest.NotificationRow{})
	exec(t, db, `UPDATE notifications SET category = 'security' WHERE id = $1`, nid)
	exec(t, db, `INSERT INTO user_preferences (user_id, category, channel, enabled) VALUES ($1, 'security', 'sms', false)`, uid)
	id := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{NotificationID: nid, UserID: uid, Channel: "sms"})

	d := claimIDs(t, st, id)[id]
	if !d.Allowed || !d.Mandatory {
		t.Errorf("allowed %v, mandatory %v; want both", d.Allowed, d.Mandatory)
	}
}
