package fanout

// Broadcasts against real Postgres and Redis: the planner, chunk workers,
// finaliser and the sweeper's chunk rules (A4, A7, A19).
//
//	exact counts at scale                 TestBroadcast10k
//	a crash between commit and enqueue    TestChunkCrashAfterCommit (R7)
//	cancel mid-broadcast (A7)             TestCancelMidBroadcast
//	Redis wiped mid-broadcast (A4)        TestRedisWipeDuringFanout (R4 + chunks)
//	the pinned template version           TestTemplatePublishedMidBroadcast
//	back-pressure                         TestBackpressure
//
// Audience filters are covered at the store (broadcasts_test.go); the
// claim-time opt-out re-check that makes an unsubscribe mid-broadcast stick
// is the worker's (processor_test.go).

import (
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

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/platform/run"
	"github.com/zeayush/notification-system-go/internal/queue"
	"github.com/zeayush/notification-system-go/internal/store/postgres"
	"github.com/zeayush/notification-system-go/internal/template"
	"github.com/zeayush/notification-system-go/internal/testutil"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
	"github.com/zeayush/notification-system-go/internal/testutil/redistest"
	"github.com/zeayush/notification-system-go/internal/worker"
)

func TestMain(m *testing.M) { testutil.Main(m, pgtest.Start, redistest.Start) }

const emailBulk = "q:email:bulk"

type env struct {
	t         *testing.T
	db        *pgxpool.Pool
	rdb       *redis.Client
	st        *postgres.Store
	q         *queue.Queue
	svc       *Service
	planner   *Planner
	chunker   *Chunker
	finaliser *Finaliser
	sweeper   *worker.Sweeper
	client    uuid.UUID
}

type envConfig struct {
	chunk  int
	queue  func(*queue.Queue) FanoutQueue // wraps the chunker's queue
	waiter func(*queue.Queue) Waiter      // nil: never holds
}

type noWait struct{}

func (noWait) Wait(context.Context) (time.Duration, error) { return 0, nil }

func newEnv(t *testing.T, cfg envConfig) *env {
	t.Helper()
	db, rdb := pgtest.New(t), redistest.New(t)
	log := slog.New(slog.DiscardHandler)
	reg := prometheus.NewRegistry()
	m, loops := NewMetrics(reg), run.NewMetrics(reg)
	st := postgres.New(db, ids.V7{})
	q := queue.New(rdb, log)
	if err := q.EnsureGroups(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := q.InitEpoch(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	catalog := template.NewCatalog(st, clock.Real{})

	var cq FanoutQueue = q
	if cfg.queue != nil {
		cq = cfg.queue(q)
	}
	var w Waiter = noWait{}
	if cfg.waiter != nil {
		w = cfg.waiter(q)
	}
	runPlan := PlanRunner(func(ctx context.Context, fn func(PlanTx, domain.Notification) error) (bool, error) {
		return st.WithPlan(ctx, func(tx *postgres.Tx, n domain.Notification) error { return fn(tx, n) })
	})
	e := &env{
		t: t, db: db, rdb: rdb, st: st, q: q,
		svc: New(st, catalog, clock.Real{}, ids.V7{}, m, Config{
			MaxSendAt: 30 * 24 * time.Hour,
			Encode:    func(a Accepted) ([]byte, error) { return json.Marshal(a) },
		}),
		planner: NewPlanner(runPlan, st, q, PlannerConfig{Chunk: cfg.chunk, Poll: time.Second}, log, loops, m),
		chunker: NewChunker(st, cq, w, catalog, ids.V7{}, "test", ChunkerConfig{
			Workers: 1, Block: 50 * time.Millisecond,
			ReclaimEvery: time.Hour, ReclaimIdle: time.Hour, // only the sweeper repairs in these tests
			MaxAttempts: map[domain.Channel]int{domain.ChannelEmail: 3, domain.ChannelPush: 3}, CacheTTL: time.Minute,
		}, log, m),
		finaliser: NewFinaliser(st, FinaliserConfig{
			LockKey: postgres.LockCompletion, Interval: time.Second, CancelBatch: 7, Pause: 0,
		}, log, loops, m),
		sweeper: worker.NewSweeper(st, q, worker.SweepConfig{
			LockKey: postgres.LockSweeper, Interval: time.Second, EnqueueGrace: time.Second, Horizon: time.Hour,
			StaleAfter: time.Hour, Batch: 100, PassBudget: 1000,
			ChunkGrace: time.Millisecond, ChunkRequeue: time.Hour,
		}, log, worker.NewMetrics(reg), loops),
		client: pgtest.InsertClient(t, db, pgtest.ClientRow{Scopes: []string{"admin"}}),
	}
	return e
}

// users inserts n users with an email each, in one statement.
func (e *env) users(n int) {
	e.t.Helper()
	e.exec(`INSERT INTO users (id, email)
	        SELECT format('u%s', lpad(g::text, 6, '0')), format('u%s@example.com', g) FROM generate_series(1, $1) g`, n)
}

// template creates "promo" (marketing; defaults email and push) with a
// version that has sources for chs, and publishes it.
func (e *env) template(chs ...domain.Channel) {
	e.t.Helper()
	ctx := e.t.Context()
	if err := e.st.CreateTemplate(ctx, "promo", "marketing", []domain.Channel{domain.ChannelEmail, domain.ChannelPush}); err != nil {
		e.t.Fatal(err)
	}
	e.publish(chs...)
}

func (e *env) publish(chs ...domain.Channel) {
	e.t.Helper()
	ctx := e.t.Context()
	srcs := make([]domain.TemplateSource, len(chs))
	for i, ch := range chs {
		srcs[i] = domain.TemplateSource{
			TemplateRef: domain.TemplateRef{Channel: ch, Locale: "en"},
			Subject:     "Weekend offer", BodyText: "Hi {{.user.name}}", BodyHTML: "<p>Hi</p>", PushTitle: "Offer",
		}
	}
	v, err := e.st.CreateVersion(ctx, "promo", srcs)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.Publish(ctx, "promo", v); err != nil {
		e.t.Fatal(err)
	}
}

// broadcast creates a broadcast to everyone and returns its ID.
func (e *env) broadcast(channels ...domain.Channel) uuid.UUID {
	e.t.Helper()
	res, err := e.svc.Create(e.t.Context(), e.client, BroadcastCommand{
		IdempotencyKey: "b-" + uuid.NewString(), TemplateKey: "promo", Channels: channels,
		Audience: domain.Audience{All: true},
	})
	if err != nil {
		e.t.Fatal(err)
	}
	var a Accepted
	if err := json.Unmarshal(res.Body, &a); err != nil {
		e.t.Fatal(err)
	}
	return a.ID
}

func (e *env) plan() {
	e.t.Helper()
	if err := e.planner.Pass(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
}

// read returns up to n q:fanout entries, without processing them.
func (e *env) read(n int) []queue.FanoutMsg {
	e.t.Helper()
	msgs, err := e.q.ReadFanout(e.t.Context(), "test", n, 50*time.Millisecond)
	if err != nil {
		e.t.Fatal(err)
	}
	return msgs
}

// drain processes q:fanout entries until none is left.
func (e *env) drain() {
	e.t.Helper()
	for {
		msgs := e.read(10)
		if len(msgs) == 0 {
			return
		}
		for _, m := range msgs {
			e.chunker.handle(e.t.Context(), m)
		}
	}
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Exec(e.t.Context(), sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow(e.t.Context(), sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (e *env) status(id uuid.UUID) string {
	e.t.Helper()
	var s string
	if err := e.db.QueryRow(e.t.Context(), `SELECT status FROM notifications WHERE id = $1`, id).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *env) xlen(stream string) int64 {
	e.t.Helper()
	n, err := e.q.Depth(e.t.Context(), stream)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// checkExact asserts n rows, none duplicated, every chunk ENQUEUED.
func (e *env) checkExact(id uuid.UUID, rows int) {
	e.t.Helper()
	if got := e.count(`SELECT count(*) FROM deliveries WHERE notification_id = $1`, id); got != rows {
		e.t.Errorf("deliveries = %d, want %d", got, rows)
	}
	if dup := e.count(`SELECT count(*) FROM (SELECT 1 FROM deliveries WHERE notification_id = $1
	                     GROUP BY user_id, channel HAVING count(*) > 1) d`, id); dup != 0 {
		e.t.Errorf("%d duplicated (user, channel) pairs", dup)
	}
	if open := e.count(`SELECT count(*) FROM broadcast_chunks WHERE notification_id = $1 AND status <> 'ENQUEUED'`, id); open != 0 {
		e.t.Errorf("%d chunks not ENQUEUED", open)
	}
}

func TestBroadcast10k(t *testing.T) {
	if testing.Short() {
		t.Skip("10,000 users")
	}
	t.Parallel()
	e := newEnv(t, envConfig{chunk: 1000})
	e.users(10_000)
	e.template(domain.ChannelEmail)
	id := e.broadcast(domain.ChannelEmail)

	e.plan()
	if n := e.count(`SELECT count(*) FROM broadcast_chunks WHERE notification_id = $1`, id); n != 10 {
		t.Fatalf("chunks = %d, want 10", n)
	}
	e.drain()
	e.checkExact(id, 10_000)
	if s := e.status(id); s != "DISPATCHED" {
		t.Errorf("status = %s, want DISPATCHED", s)
	}
	if n := e.xlen(emailBulk); n != 10_000 {
		t.Errorf("XLEN %s = %d, want 10000", emailBulk, n)
	}

	// The worker pools are not under test here: settle the rows directly.
	e.exec(`UPDATE deliveries SET status = 'SENT' WHERE notification_id = $1`, id)
	if err := e.finaliser.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s := e.status(id); s != "COMPLETED" {
		t.Errorf("status = %s, want COMPLETED", s)
	}
	p, err := e.svc.Progress(t.Context(), id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.ChunksDone != 10 || p.ByStatus[domain.StatusSent] != 10_000 {
		t.Errorf("progress = %+v", p)
	}
}

// failOnce fails the first delivery Enqueue: the crash between CommitChunk
// and the XADD.
type failOnce struct {
	FanoutQueue
	mu     sync.Mutex
	failed bool
}

func (f *failOnce) Enqueue(ctx context.Context, items []queue.Item) error {
	f.mu.Lock()
	first := !f.failed
	f.failed = true
	f.mu.Unlock()
	if first {
		return errors.New("redis went away")
	}
	return f.FanoutQueue.Enqueue(ctx, items)
}

func TestChunkCrashAfterCommit(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envConfig{chunk: 20, queue: func(q *queue.Queue) FanoutQueue { return &failOnce{FanoutQueue: q} }})
	e.users(50)
	e.template(domain.ChannelEmail)
	id := e.broadcast(domain.ChannelEmail)
	e.plan()
	e.drain()

	if n := e.count(`SELECT count(*) FROM broadcast_chunks WHERE notification_id = $1 AND status = 'COMMITTED'`, id); n != 1 {
		t.Fatalf("COMMITTED chunks = %d, want the 1 whose enqueue failed", n)
	}
	if s := e.status(id); s != "FANNING_OUT" {
		t.Fatalf("status = %s, want FANNING_OUT until the chunk is repaired", s)
	}

	time.Sleep(5 * time.Millisecond) // past ChunkGrace
	if err := e.sweeper.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.checkExact(id, 50)
	if n := e.xlen(emailBulk); n != 50 {
		t.Errorf("XLEN = %d, want 50", n)
	}
	if s := e.status(id); s != "DISPATCHED" {
		t.Errorf("status = %s, want DISPATCHED", s)
	}
}

func TestCancelMidBroadcast(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envConfig{chunk: 10})
	e.users(30)
	e.template(domain.ChannelEmail)
	id := e.broadcast(domain.ChannelEmail)
	e.plan()

	msgs := e.read(3)
	if len(msgs) != 3 {
		t.Fatalf("read %d entries, want 3", len(msgs))
	}
	e.chunker.handle(t.Context(), msgs[0])
	if st, err := e.svc.Cancel(t.Context(), id); err != nil || st != domain.NotificationCancelling {
		t.Fatalf("Cancel = %s, %v", st, err)
	}
	for _, m := range msgs[1:] {
		e.chunker.handle(t.Context(), m) // the cache still says FANNING_OUT; CommitChunk knows better (A7)
	}
	if err := e.finaliser.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}

	if s := e.status(id); s != "CANCELLED" {
		t.Errorf("status = %s, want CANCELLED", s)
	}
	if n := e.count(`SELECT count(*) FROM deliveries WHERE notification_id = $1`, id); n != 10 {
		t.Errorf("deliveries = %d, want only the first chunk's 10", n)
	}
	if n := e.count(`SELECT count(*) FROM deliveries WHERE notification_id = $1 AND status <> 'CANCELLED'`, id); n != 0 {
		t.Errorf("%d deliveries not CANCELLED", n)
	}
	if _, err := e.svc.Cancel(t.Context(), id); !errors.Is(err, domain.ErrConflict) {
		t.Errorf("cancel after CANCELLED: %v, want ErrConflict", err)
	}
}

// A4 regression: Redis loses everything after one chunk. The rebuild puts
// back that chunk's deliveries and the other chunks' entries; the counts come
// out exact.
func TestRedisWipeDuringFanout(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envConfig{chunk: 10})
	e.users(30)
	e.template(domain.ChannelEmail)
	id := e.broadcast(domain.ChannelEmail)
	e.plan()
	msgs := e.read(1)
	e.chunker.handle(t.Context(), msgs[0])

	if err := e.rdb.FlushDB(t.Context()).Err(); err != nil { // FLUSHDB: other tests share this Redis
		t.Fatal(err)
	}
	if err := e.sweeper.Pass(t.Context()); err != nil { // epoch gone → rebuild
		t.Fatal(err)
	}
	e.drain()

	e.checkExact(id, 30)
	if n := e.xlen(emailBulk); n != 30 {
		t.Errorf("XLEN = %d, want 30: chunk 0's 10 from the rebuild, 20 from the rest", n)
	}
	if s := e.status(id); s != "DISPATCHED" {
		t.Errorf("status = %s, want DISPATCHED", s)
	}
}

// PLAN §22: a version published mid-broadcast doesn't change later chunks.
func TestTemplatePublishedMidBroadcast(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envConfig{chunk: 10})
	e.users(20)
	// Devices, so a skipped push can only be the template's doing.
	e.exec(`INSERT INTO devices (id, user_id, token, platform) SELECT gen_random_uuid(), id, 'tok-' || id, 'web' FROM users`)
	e.template(domain.ChannelEmail) // v1 can't render push
	id := e.broadcast()             // the template's defaults: email and push
	e.plan()

	msgs := e.read(2)
	e.chunker.handle(t.Context(), msgs[0])
	e.publish(domain.ChannelEmail, domain.ChannelPush) // v2 can
	e.chunker.handle(t.Context(), msgs[1])

	e.checkExact(id, 40)
	if n := e.count(`SELECT count(*) FROM deliveries WHERE notification_id = $1 AND channel = 'push'
	                  AND status = 'SKIPPED' AND skip_reason = 'no_template'`, id); n != 20 {
		t.Errorf("push rows skipped no_template = %d, want 20: every chunk uses v1", n)
	}
}

// With nothing consuming the bulk streams, chunk workers stop at the high
// watermark; as the streams drain they resume, and the broadcast finishes.
func TestBackpressure(t *testing.T) {
	t.Parallel()
	const high, chunk = 25, 10
	e := newEnv(t, envConfig{chunk: chunk, waiter: func(q *queue.Queue) Waiter {
		return queue.NewWatermark(q, queue.BulkStreams(), queue.WatermarkConfig{High: high, Low: 5, Poll: 10 * time.Millisecond})
	}})
	e.users(60)
	e.template(domain.ChannelEmail)
	id := e.broadcast(domain.ChannelEmail)
	e.plan()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { _ = e.chunker.Run(ctx); close(done) }() // joined by the deferred receive
	defer func() { cancel(); <-done }()

	// One worker: it adds a chunk only while the backlog is under high, so
	// the backlog stops between high and high + one chunk.
	time.Sleep(500 * time.Millisecond)
	if n := e.xlen(emailBulk); n < high || n > high+chunk {
		t.Fatalf("XLEN while held = %d, want %d–%d", n, high, high+chunk)
	}

	deadline := time.Now().Add(10 * time.Second)
	for e.count(`SELECT count(*) FROM broadcast_chunks WHERE notification_id = $1 AND status <> 'ENQUEUED'`, id) > 0 {
		if time.Now().After(deadline) {
			t.Fatal("chunks never finished")
		}
		if n := e.xlen(emailBulk); n > high+chunk {
			t.Fatalf("XLEN = %d, above the watermark plus one chunk", n)
		}
		if err := e.rdb.Del(t.Context(), emailBulk).Err(); err != nil { // consume, as a pool would
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.checkExact(id, 60)
}
