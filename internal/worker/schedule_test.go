package worker

// Time rules end to end (Day 8), against real Postgres and Redis with the
// mover and sweeper running on short intervals:
//
//	expired before the claim → EXPIRED, never sent      TestExpiredAtClaimIsNotSent
//	a retry never outlives expires_at                   TestRetryNeverOutlivesExpiry
//	send_at within the horizon: delayed set, on time    TestSendAtIsNotSentEarly
//	send_at beyond it: SCHEDULED, promoted, on time     TestScheduledIsPromotedAndSentOnTime
//	a stray stream entry for a future row (A2)          TestScheduledNotSentEarly (integration_test.go)
//
// The horizon is the knob that makes "send_at in 2 hours" testable in
// seconds: with SCHEDULE_HORIZON = 2s, a row 3s out takes the same path as
// one 2h out.

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/run"
	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/queue"
	"github.com/zeayush/notification-system-go/internal/store/postgres"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
)

// timedLedger records when each delivery was accepted.
type timedLedger struct {
	*ledgerSender
	mu sync.Mutex
	at map[string]time.Time
}

func newTimedLedger() *timedLedger {
	return &timedLedger{ledgerSender: newLedger(nil), at: map[string]time.Time{}}
}

func (l *timedLedger) Send(ctx context.Context, m provider.Message) (provider.Result, error) {
	res, err := l.ledgerSender.Send(ctx, m)
	if err == nil {
		l.mu.Lock()
		l.at[m.DeliveryID] = time.Now()
		l.mu.Unlock()
	}
	return res, err
}

func (l *timedLedger) sentAt(id uuid.UUID) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	t, ok := l.at[id.String()]
	return t, ok
}

// delivery inserts one email delivery, with its own notification (expiring
// at expires, if set) and user, due notBefore from now.
func (e *env) delivery(status string, notBefore time.Duration, expires *time.Time) uuid.UUID {
	e.t.Helper()
	nid := pgtest.InsertNotification(e.t, e.db, pgtest.NotificationRow{ExpiresAt: expires})
	uid := pgtest.InsertUser(e.t, e.db, pgtest.UserRow{Name: "Asha", Email: "asha@example.com"})
	return pgtest.InsertDelivery(e.t, e.db, pgtest.DeliveryRow{
		NotificationID: nid, UserID: uid, Status: status, Address: "asha@example.com",
		NextAttemptAt: time.Now().Add(notBefore),
	})
}

// runSweeper runs the sweeper every 200ms with the given horizon until the
// test ends.
func (e *env) runSweeper(horizon time.Duration) {
	sw := NewSweeper(e.st, e.q, SweepConfig{
		LockKey: postgres.LockSweeper, Interval: 200 * time.Millisecond, EnqueueGrace: time.Second,
		Horizon: horizon, StaleAfter: 15 * time.Minute, Batch: 1000, PassBudget: 100_000,
	}, discard(), e.metrics, e.loops)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = run.Every(ctx, "sweeper", 200*time.Millisecond, discard(), e.loops, sw.Pass)
	}()
	e.t.Cleanup(func() { cancel(); <-done })
}

func TestExpiredAtClaimIsNotSent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	past := time.Now().Add(-time.Second)
	id := e.delivery("PENDING", 0, &past)
	e.enqueue([]uuid.UUID{id})
	l := newLedger(nil)
	e.startPool("a", l, e.poolConfig())

	e.waitFor("EXPIRED", 10*time.Second, func() bool { return pgtest.Status(t, e.db, id) == "EXPIRED" })
	if n := l.count(id); n != 0 {
		t.Fatalf("ledger = %d; an expired delivery was sent", n)
	}
	if n := e.events(id, domain.EventExpired); n != 1 {
		t.Errorf("expired events = %d; want 1", n)
	}
}

// The provider fails forever and the OTP expires in 3s. With backoff base
// 2s the second retry would land past expiry, so the delivery ends EXPIRED
// at that failure: never FAILED max_attempts, never retried after expiry.
func TestRetryNeverOutlivesExpiry(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	expires := time.Now().Add(3 * time.Second)
	id := e.delivery("PENDING", 0, &expires)
	e.enqueue([]uuid.UUID{id})
	e.startMover()
	l := newLedger(func(int) (time.Duration, error) { return 0, provider.Retryable("http_503", 0, nil) })
	// Rand 0.999: attempt 1 waits ~2s (inside the window), attempt 2 ~4s (past it).
	e.startPoolWithPolicy("a", l, e.poolConfig(), Policy{Base: 2 * time.Second, Cap: time.Minute, Rand: func() float64 { return 0.999 }})

	start := time.Now()
	e.waitFor("EXPIRED", 10*time.Second, func() bool { return pgtest.Status(t, e.db, id) == "EXPIRED" })
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("EXPIRED after %v; want by about the 3s expiry", took)
	}
	if a := e.count(`SELECT attempts FROM deliveries WHERE id = $1`, id); a != 2 {
		t.Errorf("attempts = %d; want 2", a)
	}
	if n := e.events(id, domain.EventFailed); n != 0 {
		t.Errorf("failed events = %d; want 0 (it expired, it didn't run out of attempts)", n)
	}
}

func TestSendAtIsNotSentEarly(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sendAt := time.Now().Add(3 * time.Second)
	id := e.delivery("PENDING", time.Until(sendAt), nil)
	if err := e.q.Delay(t.Context(), []queue.DelayedItem{{Item: queue.Item{Stream: emailHigh, DeliveryID: id}, Due: sendAt}}); err != nil {
		t.Fatal(err)
	}
	e.startMover()
	l := newTimedLedger()
	e.startPool("a", l, e.poolConfig())

	time.Sleep(2 * time.Second)
	if _, ok := l.sentAt(id); ok {
		t.Fatal("sent 1s before send_at")
	}
	e.waitFor("SENT", 5*time.Second, func() bool { return pgtest.Status(t, e.db, id) == "SENT" })
	if at, _ := l.sentAt(id); at.Before(sendAt.Add(-e.poolConfig().Skew)) {
		t.Errorf("sent at %v; send_at %v", at, sendAt)
	}
}

func TestScheduledIsPromotedAndSentOnTime(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sendAt := time.Now().Add(3 * time.Second)
	id := e.delivery("SCHEDULED", time.Until(sendAt), nil) // beyond the 2s horizon: nothing in Redis
	e.runSweeper(2 * time.Second)
	e.startMover()
	l := newTimedLedger()
	e.startPool("a", l, e.poolConfig())

	e.waitFor("promotion", 5*time.Second, func() bool { return pgtest.Status(t, e.db, id) != "SCHEDULED" })
	if _, ok := l.sentAt(id); ok {
		t.Fatal("sent at promotion, before send_at")
	}
	e.waitFor("SENT", 6*time.Second, func() bool { return pgtest.Status(t, e.db, id) == "SENT" })
	if at, _ := l.sentAt(id); at.Before(sendAt.Add(-e.poolConfig().Skew)) {
		t.Errorf("sent at %v; send_at %v", at, sendAt)
	}
	if n := l.count(id); n != 1 {
		t.Errorf("ledger = %d; want 1", n)
	}
}
