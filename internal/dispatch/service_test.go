package dispatch_test

// Integration tests: real Postgres and Redis, because the transaction and
// idempotency semantics are the thing under test.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"

	"github.com/zeayush/notification-system-go/internal/dispatch"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/queue"
	"github.com/zeayush/notification-system-go/internal/store/postgres"
	"github.com/zeayush/notification-system-go/internal/template"
	"github.com/zeayush/notification-system-go/internal/template/seed"
	"github.com/zeayush/notification-system-go/internal/testutil"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
	"github.com/zeayush/notification-system-go/internal/testutil/redistest"
)

func TestMain(m *testing.M) { testutil.Main(m, pgtest.Start, redistest.Start) }

type env struct {
	svc    *dispatch.Service
	db     *pgxpool.Pool
	rdb    redis.UniversalClient
	clock  *clock.Manual
	client uuid.UUID
}

// newEnv wires the service as cmd/api does, on a fresh database with the
// booking_confirmed template seeded. rdb nil means a fresh test Redis.
func newEnv(t *testing.T, rdb redis.UniversalClient) *env {
	t.Helper()
	ctx := t.Context()
	db := pgtest.New(t)
	if rdb == nil {
		rdb = redistest.New(t)
	}
	st := postgres.New(db, ids.V7{})
	log := slog.New(slog.DiscardHandler)

	files, err := seed.Load(seed.HotelFS())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Key == "booking_confirmed" {
			files = []seed.File{f}
			break
		}
	}
	if _, err := seed.Apply(ctx, template.NewAdmin(st, template.NewRenderer(st)), files); err != nil {
		t.Fatal(err)
	}

	q := queue.New(rdb, log)
	clk := clock.NewManual(time.Now())
	runTx := dispatch.TxRunner(func(ctx context.Context, fn func(dispatch.Tx) error) error {
		return st.WithTx(ctx, func(tx *postgres.Tx) error { return fn(tx) })
	})
	svc := dispatch.New(runTx, st, q, template.NewCatalog(st, clk), clk, ids.V7{}, log,
		dispatch.NewMetrics(prometheus.NewRegistry()), dispatch.Config{
			Horizon: time.Hour,
			MaxAttempts: map[domain.Channel]int{
				domain.ChannelPush: 5, domain.ChannelEmail: 8, domain.ChannelSMS: 4,
			},
			MaxSendAt:   dispatch.DefaultMaxSendAt,
			PhoneRegion: "IN",
			Encode:      func(a dispatch.Accepted) ([]byte, error) { return json.Marshal(a) },
		})
	return &env{svc: svc, db: db, rdb: rdb, clock: clk, client: pgtest.InsertClient(t, db, pgtest.ClientRow{})}
}

func command(key string) dispatch.SendCommand {
	return dispatch.SendCommand{
		IdempotencyKey: key,
		TemplateKey:    "booking_confirmed",
		Channels: []domain.Channel{
			domain.ChannelEmail, domain.ChannelWhatsApp, domain.ChannelPush, domain.ChannelSMS,
		},
		To: dispatch.Recipient{UserID: "guest_42", Name: "Asha", Email: "asha@example.com", Phone: "+919812345678"},
		Data: map[string]any{
			"reservation_id": "R-8F3K2Q", "check_in": "2027-01-24", "amount_paise": json.Number("845000"),
		},
		Priority: domain.PriorityHigh,
	}
}

func decode(t *testing.T, body []byte) dispatch.Accepted {
	t.Helper()
	var a dispatch.Accepted
	if err := json.Unmarshal(body, &a); err != nil {
		t.Fatalf("body %s: %v", body, err)
	}
	return a
}

func count(t *testing.T, db *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func xlen(t *testing.T, rdb redis.UniversalClient, stream string) int64 {
	t.Helper()
	n, err := rdb.XLen(t.Context(), stream).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		t.Fatal(err)
	}
	return n
}

func TestSend_HappyPath(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	res, err := e.svc.Send(t.Context(), e.client, command("k1"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Replayed || res.Deferred {
		t.Fatalf("result = %+v", res)
	}
	a := decode(t, res.Body)
	want := []struct {
		ch     domain.Channel
		status domain.Status
		reason domain.SkipReason
	}{
		{domain.ChannelEmail, domain.StatusPending, ""},
		{domain.ChannelWhatsApp, domain.StatusSkipped, domain.SkipUnsupportedChannel},
		{domain.ChannelPush, domain.StatusSkipped, domain.SkipNoDevice},
		{domain.ChannelSMS, domain.StatusPending, ""},
	}
	if len(a.Deliveries) != len(want) {
		t.Fatalf("deliveries = %+v", a.Deliveries)
	}
	for i, w := range want {
		d := a.Deliveries[i]
		if d.Channel != w.ch || d.Status != w.status || d.Reason != w.reason {
			t.Errorf("delivery %d = %+v; want %s %s %q", i, d, w.ch, w.status, w.reason)
		}
	}

	if n := count(t, e.db, `SELECT count(*) FROM notifications WHERE id = $1 AND template_version = 1`, a.ID); n != 1 {
		t.Errorf("notification rows = %d", n)
	}
	if n := count(t, e.db, `SELECT count(*) FROM deliveries WHERE notification_id = $1`, a.ID); n != 4 {
		t.Errorf("delivery rows = %d; want 4", n)
	}
	if n := count(t, e.db, `SELECT count(*) FROM deliveries WHERE notification_id = $1 AND enqueued_at IS NOT NULL`, a.ID); n != 2 {
		t.Errorf("enqueued rows = %d; want 2", n)
	}
	if n := count(t, e.db, `SELECT count(*) FROM users WHERE id = 'guest_42' AND phone_e164 = '+919812345678'`); n != 1 {
		t.Error("recipient not upserted")
	}
	if xlen(t, e.rdb, "q:email:high") != 1 || xlen(t, e.rdb, "q:sms:high") != 1 || xlen(t, e.rdb, "q:push:high") != 0 {
		t.Error("stream lengths wrong; want one entry each on email and sms")
	}
}

func TestSend_ReplayIsByteIdentical(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	first, err := e.svc.Send(t.Context(), e.client, command("k1"))
	if err != nil {
		t.Fatal(err)
	}
	again, err := e.svc.Send(t.Context(), e.client, command("k1"))
	if err != nil {
		t.Fatal(err)
	}
	if !again.Replayed || !bytes.Equal(again.Body, first.Body) {
		t.Fatalf("replay = %+v (%s); want Replayed and the body %s", again, again.Body, first.Body)
	}
	if n := count(t, e.db, `SELECT count(*) FROM deliveries`); n != 4 {
		t.Errorf("delivery rows = %d after replay; want 4", n)
	}
	if xlen(t, e.rdb, "q:email:high") != 1 {
		t.Error("replay enqueued again")
	}

	// The same key from another client is a different request.
	other := pgtest.InsertClient(t, e.db, pgtest.ClientRow{})
	res, err := e.svc.Send(t.Context(), other, command("k1"))
	if err != nil || res.Replayed {
		t.Fatalf("other client: %+v, %v; want a new notification", res, err)
	}
}

func TestSend_ReusedKeyWithDifferentBody(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	if _, err := e.svc.Send(t.Context(), e.client, command("k1")); err != nil {
		t.Fatal(err)
	}
	changed := command("k1")
	changed.Data["reservation_id"] = "R-OTHER"
	if _, err := e.svc.Send(t.Context(), e.client, changed); !errors.Is(err, domain.ErrIdempotencyKeyReused) {
		t.Fatalf("err = %v; want ErrIdempotencyKeyReused", err)
	}
}

// Once retention has cleared the stored response, the same request is a 409,
// never a second send; a different body is still a 422.
func TestSend_ReplayAfterRetentionWindow(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	if _, err := e.svc.Send(t.Context(), e.client, command("k1")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(t.Context(), `UPDATE notifications SET response = NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Send(t.Context(), e.client, command("k1")); !errors.Is(err, domain.ErrIdempotencyWindowExpired) {
		t.Fatalf("same request: err = %v; want ErrIdempotencyWindowExpired", err)
	}
	changed := command("k1")
	changed.Data["reservation_id"] = "R-OTHER"
	if _, err := e.svc.Send(t.Context(), e.client, changed); !errors.Is(err, domain.ErrIdempotencyKeyReused) {
		t.Fatalf("different body: err = %v; want ErrIdempotencyKeyReused", err)
	}
	if n := count(t, e.db, `SELECT count(*) FROM deliveries`); n != 4 {
		t.Errorf("delivery rows = %d; want 4 (nothing sent again)", n)
	}
}

func TestSend_ConcurrentDuplicates(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	const n = 10
	results := make([]dispatch.Result, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { results[i], errs[i] = e.svc.Send(t.Context(), e.client, command("dup")) })
	}
	wg.Wait()

	originals := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("send %d: %v", i, errs[i])
		}
		if !bytes.Equal(results[i].Body, results[0].Body) {
			t.Fatalf("send %d body %s differs from %s", i, results[i].Body, results[0].Body)
		}
		if !results[i].Replayed {
			originals++
		}
	}
	if originals != 1 {
		t.Errorf("%d originals; want exactly 1", originals)
	}
	if c := count(t, e.db, `SELECT count(*) FROM notifications`); c != 1 {
		t.Errorf("%d notifications; want 1", c)
	}
}

// A client retrying an OTP after expires_at must get its 202 back, not a 400:
// the idempotency lookup comes before the time rules.
func TestSend_ReplayAfterExpiry(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	cmd := command("otp")
	exp := e.clock.Now().Add(time.Second)
	cmd.ExpiresAt = &exp
	first, err := e.svc.Send(t.Context(), e.client, cmd)
	if err != nil {
		t.Fatal(err)
	}

	e.clock.Advance(time.Minute)
	again, err := e.svc.Send(t.Context(), e.client, cmd)
	if err != nil {
		t.Fatalf("retry after expiry: %v; want a replay", err)
	}
	if !again.Replayed || !bytes.Equal(again.Body, first.Body) {
		t.Fatalf("retry = %+v", again)
	}

	fresh := command("otp-2")
	fresh.ExpiresAt = &exp
	var ve *domain.ValidationError
	if _, err := e.svc.Send(t.Context(), e.client, fresh); !errors.As(err, &ve) || ve.Field != "expires_at" {
		t.Fatalf("new key, expired: err = %v; want expires_at ValidationError", err)
	}
}

func TestSend_InvalidPhoneSkipsSMSAndKeepsTheStoredPhone(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	pgtest.InsertUser(t, e.db, pgtest.UserRow{ID: "guest_42", Phone: "+919812345678"})
	cmd := command("k1")
	cmd.Channels = []domain.Channel{domain.ChannelSMS, domain.ChannelEmail}
	cmd.To.Phone = "12"

	res, err := e.svc.Send(t.Context(), e.client, cmd)
	if err != nil {
		t.Fatal(err)
	}
	a := decode(t, res.Body)
	if d := a.Deliveries[0]; d.Status != domain.StatusSkipped || d.Reason != domain.SkipInvalidAddress {
		t.Errorf("sms = %+v; want SKIPPED invalid_address", d)
	}
	if d := a.Deliveries[1]; d.Status != domain.StatusPending {
		t.Errorf("email = %+v; want PENDING", d)
	}
	if n := count(t, e.db, `SELECT count(*) FROM users WHERE id = 'guest_42' AND phone_e164 = '+919812345678'`); n != 1 {
		t.Error("the stored phone was changed")
	}
}

func TestSend_MissingRequiredVar(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	cmd := command("k1")
	delete(cmd.Data, "check_in")
	cmd.Data["amount_paise"] = nil // null counts as missing
	var tde *domain.TemplateDataError
	if _, err := e.svc.Send(t.Context(), e.client, cmd); !errors.As(err, &tde) {
		t.Fatalf("err = %v; want TemplateDataError", err)
	}
	if len(tde.Missing) != 2 || tde.Missing[0] != "amount_paise" || tde.Missing[1] != "check_in" {
		t.Errorf("missing = %v; want [amount_paise check_in]", tde.Missing)
	}
	if n := count(t, e.db, `SELECT count(*) FROM notifications`); n != 0 {
		t.Errorf("%d notifications written for a rejected request", n)
	}
}

// Required variables are those of the requested channels only: push doesn't
// use amount_paise.
func TestSend_RequiredVarsFollowTheRequestedChannels(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	cmd := command("k1")
	cmd.Channels = []domain.Channel{domain.ChannelPush}
	delete(cmd.Data, "amount_paise")
	if _, err := e.svc.Send(t.Context(), e.client, cmd); err != nil {
		t.Fatalf("push-only without amount_paise: %v", err)
	}
}

func TestSend_DefaultChannels(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	cmd := command("k1")
	cmd.Channels = nil
	res, err := e.svc.Send(t.Context(), e.client, cmd)
	if err != nil {
		t.Fatal(err)
	}
	a := decode(t, res.Body)
	if len(a.Deliveries) != 2 || a.Deliveries[0].Channel != domain.ChannelEmail || a.Deliveries[1].Channel != domain.ChannelSMS {
		t.Errorf("deliveries = %+v; want the template defaults email, sms", a.Deliveries)
	}
	if n := count(t, e.db, `SELECT count(*) FROM notifications WHERE channels IS NULL`); n != 1 {
		t.Error("channels stored as given; want NULL for the defaults")
	}
}

func TestSend_SendAtWithinTheHorizonIsDelayed(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	cmd := command("k1")
	cmd.Channels = []domain.Channel{domain.ChannelEmail}
	due := e.clock.Now().Add(10 * time.Minute).Truncate(time.Millisecond)
	cmd.SendAt = &due

	res, err := e.svc.Send(t.Context(), e.client, cmd)
	if err != nil {
		t.Fatal(err)
	}
	d := decode(t, res.Body).Deliveries[0]
	if d.Status != domain.StatusPending {
		t.Fatalf("status = %s; want PENDING", d.Status)
	}
	if xlen(t, e.rdb, "q:email:high") != 0 {
		t.Error("a delayed delivery is in the stream")
	}
	member := queue.DelayedMember(queue.Item{Stream: "q:email:high", DeliveryID: d.ID})
	score, err := e.rdb.ZScore(t.Context(), queue.KeyDelayed, member).Result()
	if err != nil {
		t.Fatalf("q:delayed entry: %v", err)
	}
	if int64(score) != due.UnixMilli() {
		t.Errorf("score = %v; want %d", score, due.UnixMilli())
	}
	var next time.Time
	if err := e.db.QueryRow(t.Context(), `SELECT next_attempt_at FROM deliveries WHERE id = $1`, d.ID).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if !next.Equal(due) {
		t.Errorf("next_attempt_at = %v; want send_at %v (A2)", next, due)
	}
}

func TestSend_SendAtBeyondTheHorizonIsScheduled(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	cmd := command("k1")
	cmd.Channels = []domain.Channel{domain.ChannelEmail}
	due := e.clock.Now().Add(2 * time.Hour)
	cmd.SendAt = &due

	res, err := e.svc.Send(t.Context(), e.client, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if d := decode(t, res.Body).Deliveries[0]; d.Status != domain.StatusScheduled {
		t.Fatalf("status = %s; want SCHEDULED", d.Status)
	}
	if n, _ := e.rdb.ZCard(t.Context(), queue.KeyDelayed).Result(); n != 0 || xlen(t, e.rdb, "q:email:high") != 0 {
		t.Error("a scheduled delivery is in Redis")
	}
	if n := count(t, e.db, `SELECT count(*) FROM deliveries WHERE enqueued_at IS NULL`); n != 1 {
		t.Error("a scheduled delivery is marked enqueued")
	}
}

func TestSend_TimeAndTemplateErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)

	far := command("far")
	farAt := e.clock.Now().Add(31 * 24 * time.Hour)
	far.SendAt = &farAt
	var ve *domain.ValidationError
	if _, err := e.svc.Send(t.Context(), e.client, far); !errors.As(err, &ve) || ve.Field != "send_at" {
		t.Errorf("send_at +31d: err = %v; want send_at ValidationError", err)
	}

	unknown := command("unknown")
	unknown.TemplateKey = "no_such_template"
	if _, err := e.svc.Send(t.Context(), e.client, unknown); !errors.Is(err, domain.ErrTemplateNotFound) {
		t.Errorf("unknown template: err = %v; want ErrTemplateNotFound", err)
	}
}

// Redis down at accept time: still accepted, rows committed, nothing marked
// enqueued, so the sweeper's rule R1 picks them up.
func TestSend_RedisDownIsDeferred(t *testing.T) {
	t.Parallel()
	dead := redis.NewClient(&redis.Options{
		Addr: "127.0.0.1:1", DialTimeout: 100 * time.Millisecond, MaxRetries: -1,
	})
	t.Cleanup(func() { _ = dead.Close() })
	e := newEnv(t, dead)

	res, err := e.svc.Send(t.Context(), e.client, command("k1"))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Deferred || res.Replayed {
		t.Fatalf("result = %+v; want Deferred", res)
	}
	a := decode(t, res.Body)
	if n := count(t, e.db, `SELECT count(*) FROM deliveries WHERE notification_id = $1 AND status = 'PENDING'`, a.ID); n != 2 {
		t.Errorf("pending rows = %d; want 2", n)
	}
	if n := count(t, e.db, `SELECT count(*) FROM deliveries WHERE enqueued_at IS NOT NULL`); n != 0 {
		t.Errorf("%d rows marked enqueued with Redis down", n)
	}

	// The replay is the same body; whether the original was deferred is not
	// part of it (A8).
	again, err := e.svc.Send(t.Context(), e.client, command("k1"))
	if err != nil || !bytes.Equal(again.Body, res.Body) {
		t.Fatalf("replay: %v, %s", err, again.Body)
	}
}
