package worker

// The worker's guarantees (PLAN §2) against real Postgres and Redis:
//
//	at-least-once, no loss           TestSendsEachDeliveryOnce, TestRedisWipe, TestWorkerDiesAfterClaim
//	Redis is disposable (A3)         TestRedisWipe
//	retries with backoff             TestRetryThenSuccess
//	a late worker can't win (A1)     TestStaleOutcomeIsFenced (and the duplicate it costs, measured)
//	never before not-before (A2)     TestScheduledNotSentEarly
//	cancelled means not sent         TestCancelledIsNotSent
//	graceful shutdown drains         TestShutdownDrains
//	a dead consumer's entries move   TestXAutoClaim
//
// The sender is an in-test ledger rather than cmd/sink over HTTP (depguard
// keeps internal/channel out of this package); the ledger counts accepted
// sends only, exactly like the sink's.

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/platform/run"
	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/queue"
	"github.com/zeayush/notification-system-go/internal/store/postgres"
	"github.com/zeayush/notification-system-go/internal/template"
	"github.com/zeayush/notification-system-go/internal/testutil"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
	"github.com/zeayush/notification-system-go/internal/testutil/redistest"
)

func TestMain(m *testing.M) { testutil.Main(m, pgtest.Start, redistest.Start) }

const emailHigh = "q:email:high"

// ledgerSender records accepted sends per delivery. script, if set, decides
// each call's delay and error by its global call number (1-based).
type ledgerSender struct {
	script func(call int) (time.Duration, error)

	mu    sync.Mutex
	calls int
	sent  map[string]int
}

func newLedger(script func(call int) (time.Duration, error)) *ledgerSender {
	return &ledgerSender{script: script, sent: map[string]int{}}
}

func (l *ledgerSender) Name() string { return "sink" }

func (l *ledgerSender) Send(ctx context.Context, m provider.Message) (provider.Result, error) {
	l.mu.Lock()
	l.calls++
	n := l.calls
	l.mu.Unlock()

	if l.script != nil {
		delay, err := l.script(n)
		if delay > 0 {
			t := time.NewTimer(delay)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return provider.Result{}, ctx.Err()
			case <-t.C:
			}
		}
		if err != nil {
			return provider.Result{}, err
		}
	}
	l.mu.Lock()
	l.sent[m.DeliveryID]++
	l.mu.Unlock()
	return provider.Result{Provider: "sink", ProviderMsgID: fmt.Sprintf("m-%d", n)}, nil
}

// summary returns accepted sends: distinct deliveries, and extra copies.
func (l *ledgerSender) summary() (unique, duplicates int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, n := range l.sent {
		unique++
		duplicates += n - 1
	}
	return unique, duplicates
}

func (l *ledgerSender) count(id uuid.UUID) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sent[id.String()]
}

// staticRenderer renders every delivery the same way; templates aren't under
// test here. Safe for concurrent use, unlike fakeRenderer.
type staticRenderer struct{}

func (staticRenderer) Render(context.Context, domain.TemplateRef, template.Vars) (template.Rendered, error) {
	return template.Rendered{Subject: "Booking confirmed", Text: "See you soon", HTML: "<p>See you soon</p>"}, nil
}

type env struct {
	t       *testing.T
	db      *pgxpool.Pool
	rdb     *redis.Client
	st      *postgres.Store
	q       *queue.Queue
	metrics *Metrics
	loops   *run.Metrics
	nid     uuid.UUID
	seeds   int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db, rdb := pgtest.New(t), redistest.New(t)
	reg := prometheus.NewRegistry()
	e := &env{
		t: t, db: db, rdb: rdb, st: postgres.New(db, ids.V7{}), q: queue.New(rdb, discard()),
		metrics: NewMetrics(reg), loops: run.NewMetrics(reg),
		nid: pgtest.InsertNotification(t, db, pgtest.NotificationRow{}),
	}
	if err := e.q.EnsureGroups(t.Context()); err != nil {
		t.Fatal(err)
	}
	// A Redis with an epoch: no rebuild unless a test wipes it.
	if _, err := e.q.InitEpoch(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	return e
}

// seed inserts n email deliveries (each with its own user) in one statement
// and returns their IDs.
func (e *env) seed(n int, status string, notBefore time.Duration) []uuid.UUID {
	e.t.Helper()
	ctx := e.t.Context()
	e.seeds++
	prefix := fmt.Sprintf("s%d_", e.seeds)
	if _, err := e.db.Exec(ctx, `
		INSERT INTO users (id, name, locale) SELECT $1 || g, 'User ' || g, 'en' FROM generate_series(1, $2) g`,
		prefix, n); err != nil {
		e.t.Fatal(err)
	}
	rows, err := e.db.Query(ctx, `
		INSERT INTO deliveries (id, notification_id, user_id, channel, priority, status, address, max_attempts, next_attempt_at)
		SELECT gen_random_uuid(), $1, $2 || g, 'email', 'high', $3, $2 || g || '@example.com', 5,
		       now() + $4::float8 * interval '1 second'
		  FROM generate_series(1, $5) g
		RETURNING id`, e.nid, prefix, status, notBefore.Seconds(), n)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// enqueue does what the send path does after commit.
func (e *env) enqueue(ids []uuid.UUID) {
	e.t.Helper()
	items := make([]queue.Item, len(ids))
	for i, id := range ids {
		items[i] = queue.Item{Stream: emailHigh, DeliveryID: id}
	}
	if err := e.q.Enqueue(e.t.Context(), items); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.MarkEnqueued(e.t.Context(), ids); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) poolConfig() PoolConfig {
	return PoolConfig{
		Channel: domain.ChannelEmail, Priority: domain.PriorityHigh, Size: 8, Batch: 50,
		Block: 100 * time.Millisecond, Lease: 10 * time.Second, Skew: 100 * time.Millisecond,
		ReclaimEvery: time.Second, ReclaimIdle: 30 * time.Second,
		FlushEvery: 10 * time.Millisecond, // batched, as bulk pools run
	}
}

// startPool runs a pool until the returned stop is called (or the test ends).
func (e *env) startPool(consumer string, s provider.Sender, cfg PoolConfig) (stop func()) {
	e.t.Helper()
	return e.startPoolWithPolicy(consumer, s, cfg, Policy{Base: 50 * time.Millisecond, Cap: 200 * time.Millisecond})
}

func (e *env) startPoolWithPolicy(consumer string, s provider.Sender, cfg PoolConfig, pol Policy) (stop func()) {
	e.t.Helper()
	proc := NewProcessor(ProcessorDeps{
		Clock: clock.Real{}, Renderer: staticRenderer{}, Builder: BaseBuilder{Clock: clock.Real{}}, Sender: s,
		Policy: pol, SendTimeout: 5 * time.Second, Log: discard(), Metrics: e.metrics,
	})
	p := NewPool(cfg, consumer, e.st, e.q, proc, discard(), e.metrics)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					e.t.Errorf("pool %s: %v", consumer, err)
				}
			case <-time.After(15 * time.Second):
				e.t.Errorf("pool %s did not stop", consumer)
			}
		})
	}
	e.t.Cleanup(stop)
	return stop
}

func (e *env) startMover() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = run.Every(ctx, "mover", 50*time.Millisecond, discard(), e.loops, func(ctx context.Context) error {
			return e.q.MoveAllDue(ctx, time.Now, 500)
		})
	}()
	e.t.Cleanup(func() { cancel(); <-done })
}

func (e *env) sweeper() *Sweeper {
	return NewSweeper(e.st, e.q, SweepConfig{
		LockKey: postgres.LockSweeper, Interval: time.Hour, EnqueueGrace: time.Second, Horizon: time.Hour,
		StaleAfter: 15 * time.Minute, Batch: 1000, PassBudget: 100_000,
	}, discard(), e.metrics, e.loops)
}

func (e *env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow(e.t.Context(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) statusCount(status string) int {
	return e.count(`SELECT count(*) FROM deliveries WHERE status = $1`, status)
}

func (e *env) events(id uuid.UUID, typ domain.EventType) int {
	return e.count(`SELECT count(*) FROM delivery_events WHERE delivery_id = $1 AND type = $2`, id, string(typ))
}

// waitFor polls cond until it holds or timeout passes.
func (e *env) waitFor(what string, timeout time.Duration, cond func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			e.t.Fatalf("timed out after %v waiting for %s", timeout, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSendsEachDeliveryOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ids := e.seed(1000, "PENDING", 0)
	e.enqueue(ids)
	l := newLedger(nil)
	e.startPool("a", l, e.poolConfig())
	e.startPool("b", l, e.poolConfig()) // two consumers on one stream

	e.waitFor("1000 SENT", 30*time.Second, func() bool { return e.statusCount("SENT") == 1000 })
	if u, d := l.summary(); u != 1000 || d != 0 {
		t.Fatalf("ledger: %d unique, %d duplicates; want 1000, 0", u, d)
	}
}

func TestRetryThenSuccess(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.seed(1, "PENDING", 0)[0]
	e.enqueue([]uuid.UUID{id})
	e.startMover()
	l := newLedger(func(call int) (time.Duration, error) {
		if call <= 2 {
			return 0, provider.Retryable("http_503", 0, nil)
		}
		return 0, nil
	})
	e.startPool("a", l, e.poolConfig())

	e.waitFor("SENT", 15*time.Second, func() bool { return e.statusCount("SENT") == 1 })
	if a := e.count(`SELECT attempts FROM deliveries WHERE id = $1`, id); a != 3 {
		t.Errorf("attempts = %d; want 3", a)
	}
	for typ, want := range map[domain.EventType]int{
		domain.EventAttemptFailed: 2, domain.EventRetryScheduled: 2, domain.EventSent: 1,
	} {
		if got := e.events(id, typ); got != want {
			t.Errorf("%s events = %d; want %d", typ, got, want)
		}
	}
}

func TestWorkerDiesAfterClaim(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	id := e.seed(1, "PENDING", 0)[0]
	e.enqueue([]uuid.UUID{id})

	// A worker reads the entry, claims the row with a 1s lease, and dies.
	if msgs, err := e.q.Read(ctx, emailHigh, queue.GroupWorkers, "dead", 10, 100*time.Millisecond); err != nil || len(msgs) != 1 {
		t.Fatalf("read: %v, %v", msgs, err)
	}
	if got, err := e.st.ClaimBatch(ctx, []uuid.UUID{id}, time.Second, 0); err != nil || len(got) != 1 {
		t.Fatalf("claim: %v, %v", got, err)
	}
	time.Sleep(1100 * time.Millisecond)
	if err := e.sweeper().Pass(ctx); err != nil { // R2: RETRY, re-enqueued
		t.Fatal(err)
	}

	l := newLedger(nil)
	e.startPool("live", l, e.poolConfig())
	e.waitFor("SENT", 15*time.Second, func() bool { return e.statusCount("SENT") == 1 })
	if a := e.count(`SELECT attempts FROM deliveries WHERE id = $1`, id); a != 2 || l.count(id) != 1 {
		t.Fatalf("attempts %d, ledger %d; want 2 and 1", a, l.count(id))
	}
}

// A1 end to end: attempt 1 is still sending when its lease expires; the
// sweeper re-queues; attempt 2 sends and wins; attempt 1's late SENT is fenced
// out and recorded. The ledger shows the duplicate this costs.
func TestStaleOutcomeIsFenced(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.seed(1, "PENDING", 0)[0]
	e.enqueue([]uuid.UUID{id})
	l := newLedger(func(call int) (time.Duration, error) {
		if call == 1 {
			return 2500 * time.Millisecond, nil // outlives the 1s lease
		}
		return 0, nil
	})
	cfg := e.poolConfig()
	cfg.Lease, cfg.Size = time.Second, 2
	e.startPool("a", l, cfg)

	time.Sleep(1200 * time.Millisecond)
	if err := e.sweeper().Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.waitFor("the stale outcome", 15*time.Second, func() bool { return e.events(id, domain.EventStaleOutcome) == 1 })

	if s := pgtest.Status(t, e.db, id); s != "SENT" {
		t.Errorf("status = %s; want SENT", s)
	}
	if a := e.count(`SELECT attempts FROM deliveries WHERE id = $1`, id); a != 2 {
		t.Errorf("attempts = %d; want 2", a)
	}
	if n := l.count(id); n != 2 {
		t.Errorf("ledger = %d; want 2 (the measured duplicate)", n)
	}
	if n := promtest.ToFloat64(e.metrics.stale.WithLabelValues("email")); n != 1 {
		t.Errorf("stale outcomes metric = %v; want 1", n)
	}
}

// TestRedisWipe is the Day 4 exit criterion: Redis loses everything, and
// Postgres alone is enough to finish every delivery.
func TestRedisWipe(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	ids := e.seed(10_000, "PENDING", 0)
	e.enqueue(ids)
	l := newLedger(nil)

	// Some progress first, so the wipe hits a stream that is part done.
	stop := e.startPool("before", l, e.poolConfig())
	e.waitFor("some sends", 30*time.Second, func() bool { return e.statusCount("SENT") >= 1000 })
	stop()

	if err := e.rdb.FlushDB(ctx).Err(); err != nil { // FLUSHDB: other tests share this Redis
		t.Fatal(err)
	}
	if err := e.sweeper().Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if n := promtest.ToFloat64(e.metrics.rebuilds); n != 1 {
		t.Fatalf("rebuilds = %v; want 1", n)
	}
	if err := e.sweeper().Pass(ctx); err != nil { // the epoch is back: no second rebuild
		t.Fatal(err)
	}
	if n := promtest.ToFloat64(e.metrics.rebuilds); n != 1 {
		t.Fatalf("rebuilds after a second pass = %v; want still 1", n)
	}

	e.startPool("after-1", l, e.poolConfig())
	e.startPool("after-2", l, e.poolConfig())
	e.waitFor("10,000 SENT", 60*time.Second, func() bool { return e.statusCount("SENT") == 10_000 })
	u, d := l.summary()
	if u != 10_000 {
		t.Fatalf("ledger: %d unique; want 10000 (missing %d)", u, 10_000-u)
	}
	if d != 0 {
		t.Errorf("ledger: %d duplicates; want 0 after a graceful stop", d)
	}
}

// A2: a stray entry for a row that isn't due yet must not send it early.
func TestScheduledNotSentEarly(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	id := e.seed(1, "PENDING", 2*time.Second)[0]
	var notBefore time.Time
	if err := e.db.QueryRow(ctx, `SELECT next_attempt_at FROM deliveries WHERE id = $1`, id).Scan(&notBefore); err != nil {
		t.Fatal(err)
	}
	e.enqueue([]uuid.UUID{id}) // the stray entry
	if err := e.q.Delay(ctx, []queue.DelayedItem{{Item: queue.Item{Stream: emailHigh, DeliveryID: id}, Due: notBefore}}); err != nil {
		t.Fatal(err)
	}
	e.startMover()
	l := newLedger(nil)
	e.startPool("a", l, e.poolConfig())

	time.Sleep(time.Second)
	if l.count(id) != 0 {
		t.Fatal("sent before its not-before time")
	}
	e.waitFor("SENT", 15*time.Second, func() bool { return e.statusCount("SENT") == 1 })
	var sentAt time.Time
	if err := e.db.QueryRow(ctx, `SELECT sent_at FROM deliveries WHERE id = $1`, id).Scan(&sentAt); err != nil {
		t.Fatal(err)
	}
	if sentAt.Before(notBefore.Add(-e.poolConfig().Skew)) {
		t.Errorf("sent at %v; not before %v", sentAt, notBefore)
	}
}

func TestCancelledIsNotSent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	ids := e.seed(1, "CANCELLED", 0)
	e.enqueue(ids)
	l := newLedger(nil)
	e.startPool("a", l, e.poolConfig())

	e.waitFor("the entry acked", 10*time.Second, func() bool {
		n, err := e.q.Depth(ctx, emailHigh)
		return err == nil && n == 0
	})
	if u, _ := l.summary(); u != 0 || pgtest.Status(t, e.db, ids[0]) != "CANCELLED" {
		t.Fatalf("ledger %d; status %s", u, pgtest.Status(t, e.db, ids[0]))
	}
}

func TestShutdownDrains(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ids := e.seed(20, "PENDING", 0)
	e.enqueue(ids)
	l := newLedger(func(int) (time.Duration, error) { return 500 * time.Millisecond, nil })
	cfg := e.poolConfig()
	cfg.Size = 20
	stop := e.startPool("a", l, cfg)

	e.waitFor("sends in flight", 10*time.Second, func() bool { return e.statusCount("SENDING") > 0 })
	stop() // mid-batch

	if n := e.statusCount("SENDING"); n != 0 {
		t.Fatalf("%d rows left SENDING after a graceful stop", n)
	}
	sent := e.statusCount("SENT")
	if u, _ := l.summary(); sent == 0 || u != sent {
		t.Fatalf("SENT %d, ledger %d: in-flight sends must complete and be recorded", sent, u)
	}
}

func TestXAutoClaim(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ids := e.seed(1, "PENDING", 0)
	e.enqueue(ids)
	// Consumer A reads and dies before claiming or acking.
	if msgs, err := e.q.Read(t.Context(), emailHigh, queue.GroupWorkers, "dead", 10, 100*time.Millisecond); err != nil || len(msgs) != 1 {
		t.Fatalf("read: %v, %v", msgs, err)
	}
	cfg := e.poolConfig()
	cfg.ReclaimEvery, cfg.ReclaimIdle = 100*time.Millisecond, 100*time.Millisecond
	l := newLedger(nil)
	e.startPool("b", l, cfg)

	e.waitFor("SENT by b", 10*time.Second, func() bool { return e.statusCount("SENT") == 1 })
	if l.count(ids[0]) != 1 {
		t.Fatal("ledger doesn't show the send")
	}
}
