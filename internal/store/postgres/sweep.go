package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// The repair sweeper's queries (A3). Each returns the rows whose queue entry
// it should (re)create, as domain.QueuedRef. They never wait on a worker:
// selects take no locks, and updates skip locked rows. Every time comparison
// uses the database clock (A11); durations travel as float seconds.
//
// Common columns, in QueuedRef order.
const queuedCols = `id, channel, priority, status, next_attempt_at, next_attempt_at <= now()`

func scanQueued(rows pgx.Rows) ([]domain.QueuedRef, error) {
	defer rows.Close()
	var out []domain.QueuedRef
	for rows.Next() {
		var (
			r                         domain.QueuedRef
			channel, priority, status string
		)
		if err := rows.Scan(&r.ID, &channel, &priority, &status, &r.NotBefore, &r.Due); err != nil {
			return nil, fmt.Errorf("scan queued: %w", err)
		}
		r.Channel, r.Priority, r.Status = domain.Channel(channel), domain.Priority(priority), domain.Status(status)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("scan queued: %w", err)
	}
	return out, nil
}

func (s *Store) queued(ctx context.Context, rule, sql string, args ...any) ([]domain.QueuedRef, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rule, mapErr(err))
	}
	out, err := scanQueued(rows)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rule, mapErr(err))
	}
	return out, nil
}

// R1. Index: deliveries_never_enqueued.
const neverEnqueuedSQL = `
SELECT ` + queuedCols + ` FROM deliveries
 WHERE enqueued_at IS NULL AND status IN ('PENDING','RETRY')
   AND next_attempt_at <= now() - $1::float8 * interval '1 second'
 ORDER BY next_attempt_at, id
 LIMIT $2`

// NeverEnqueued (R1) returns due PENDING/RETRY rows that were never written
// to Redis: a crash between commit and XADD, or Redis down at accept time.
// grace keeps it from racing the normal enqueue right after a commit.
func (s *Store) NeverEnqueued(ctx context.Context, grace time.Duration, limit int) ([]domain.QueuedRef, error) {
	return s.queued(ctx, "never enqueued", neverEnqueuedSQL, grace.Seconds(), limit)
}

// R2. The event insert rides in the same statement. Index: deliveries_active.
const expireLeasesSQL = `
WITH expired AS (
  UPDATE deliveries d
     SET status = 'RETRY', next_attempt_at = now(), locked_until = NULL, enqueued_at = NULL, updated_at = now()
   WHERE d.id IN (SELECT id FROM deliveries
                   WHERE status = 'SENDING' AND locked_until < now()
                   ORDER BY locked_until
                   LIMIT $1
                   FOR UPDATE SKIP LOCKED)
  RETURNING d.id, d.channel, d.priority, d.status, d.next_attempt_at, d.attempts
), ev AS (
  INSERT INTO delivery_events (delivery_id, type, meta)
  SELECT id, 'attempt_failed', jsonb_build_object('reason', 'lease_expired', 'attempt', attempts) FROM expired
)
SELECT id, channel, priority, status, next_attempt_at, true FROM expired`

// ExpireLeases (R2) turns SENDING rows whose lease ran out (the worker died
// or stalled) into RETRY, due now, and returns them for re-enqueueing.
//
// The dead attempt counts against max_attempts: whether it reached the
// provider is unknown. So a row that died on its last attempt gets one more
// send, and fails for good if that one fails too.
//
// A stalled worker that wakes up later can't overwrite the new attempt: its
// outcome carries the old attempt number and is fenced out (A1).
func (s *Store) ExpireLeases(ctx context.Context, limit int) ([]domain.QueuedRef, error) {
	return s.queued(ctx, "expire leases", expireLeasesSQL, limit)
}

// R3. Index: deliveries_active; the join is by notifications_pkey. A row
// whose notification has already expired (the sweeper was down past it) goes
// straight to EXPIRED, with its event, and is not returned.
const promoteScheduledSQL = `
WITH due AS (
  SELECT d.id, coalesce(n.expires_at < now(), false) AS expired
    FROM deliveries d
    JOIN notifications n ON n.id = d.notification_id
   WHERE d.status = 'SCHEDULED' AND d.next_attempt_at < now() + $1::float8 * interval '1 second'
   ORDER BY d.next_attempt_at, d.id
   LIMIT $2
   FOR UPDATE OF d SKIP LOCKED
), moved AS (
  UPDATE deliveries d
     SET status = CASE WHEN due.expired THEN 'EXPIRED' ELSE 'PENDING' END,
         enqueued_at = NULL, updated_at = now()
    FROM due
   WHERE d.id = due.id
  RETURNING d.id, d.channel, d.priority, d.status, d.next_attempt_at, d.next_attempt_at <= now() AS due_now
), ev AS (
  INSERT INTO delivery_events (delivery_id, type, meta)
  SELECT id, 'expired', '{"reason":"expired_before_send"}'::jsonb FROM moved WHERE status = 'EXPIRED'
)
SELECT id, channel, priority, status, next_attempt_at, due_now FROM moved WHERE status = 'PENDING'`

// PromoteScheduled (R3) moves SCHEDULED rows whose send time is within the
// horizon to PENDING and returns them, for the delayed set. next_attempt_at
// is unchanged: the claim still won't take them early (A2). Rows whose
// notification expired meanwhile become EXPIRED instead; they use up part of
// limit, so a page can come back short with more to do (the next pass gets
// them).
func (s *Store) PromoteScheduled(ctx context.Context, horizon time.Duration, limit int) ([]domain.QueuedRef, error) {
	return s.queued(ctx, "promote scheduled", promoteScheduledSQL, horizon.Seconds(), limit)
}

// R4. Keyset over (status, next_attempt_at, id), exactly deliveries_active's
// key (A10), so each page is an index range scan however deep the backlog.
const activePageSQL = `
SELECT ` + queuedCols + ` FROM deliveries
 WHERE status IN ('PENDING','RETRY')
   AND ($1::text IS NULL OR (status, next_attempt_at, id) > ($1::text, $2::timestamptz, $3::uuid))
 ORDER BY status, next_attempt_at, id
 LIMIT $4`

// ActivePage (R4, the rebuild after a Redis wipe) returns the next page of
// PENDING and RETRY rows after the given row (nil: from the start). Pass the
// last row of a page to get the next; a short page is the last.
func (s *Store) ActivePage(ctx context.Context, after *domain.QueuedRef, limit int) ([]domain.QueuedRef, error) {
	var (
		status *string
		at     *time.Time
		id     any
	)
	if after != nil {
		st := string(after.Status)
		status, at, id = &st, &after.NotBefore, after.ID
	}
	return s.queued(ctx, "active page", activePageSQL, status, at, id, limit)
}

// R5. Index: deliveries_active.
const staleSQL = `
UPDATE deliveries d
   SET enqueued_at = now(), updated_at = now()
 WHERE d.id IN (SELECT id FROM deliveries
                 WHERE status IN ('PENDING','RETRY')
                   AND next_attempt_at < now() - $1::float8 * interval '1 second'
                   AND coalesce(enqueued_at, '-infinity') < now() - $1::float8 * interval '1 second'
                 ORDER BY next_attempt_at, id
                 LIMIT $2
                 FOR UPDATE SKIP LOCKED)
RETURNING ` + queuedCols

// Stale (R5, the backstop) returns PENDING/RETRY rows that have been due, and
// enqueued, for longer than staleAfter: something lost them in a way R1–R4
// can't see (partial AOF loss, a bug). It sets enqueued_at, so the next pass
// doesn't return them again for another staleAfter. staleAfter must be well
// above any healthy backlog's age, or it re-adds healthy entries (A3).
func (s *Store) Stale(ctx context.Context, staleAfter time.Duration, limit int) ([]domain.QueuedRef, error) {
	return s.queued(ctx, "stale", staleSQL, staleAfter.Seconds(), limit)
}
