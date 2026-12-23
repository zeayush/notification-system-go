package postgres

import (
	"context"
	"fmt"
	"time"
)

// Retention (PLAN §6 "Retention job"): batched deletes, so a run never holds
// long locks or writes one huge WAL burst. At real scale delivery_events
// would be partitioned by month and old partitions dropped, which is instant
// and leaves no dead tuples; at this size batched DELETE is the right tool.
// Every age is compared with the database clock (A11).

// JobRetention is the retention job's row in the maintenance table.
const JobRetention = "retention"

const maintenanceDueSQL = `
SELECT NOT EXISTS (SELECT 1 FROM maintenance WHERE job = $1 AND last_run_at > now() - $2::float8 * interval '1 second')`

// MaintenanceDue reports whether job last finished more than every ago (or
// never), so a restart doesn't repeat a daily job.
func (s *Store) MaintenanceDue(ctx context.Context, job string, every time.Duration) (bool, error) {
	var due bool
	if err := s.pool.QueryRow(ctx, maintenanceDueSQL, job, every.Seconds()).Scan(&due); err != nil {
		return false, fmt.Errorf("maintenance due: %w", mapErr(err))
	}
	return due, nil
}

const markMaintenanceSQL = `
INSERT INTO maintenance (job, last_run_at) VALUES ($1, now())
ON CONFLICT (job) DO UPDATE SET last_run_at = excluded.last_run_at`

// MarkMaintenance records that job finished now.
func (s *Store) MarkMaintenance(ctx context.Context, job string) error {
	if _, err := s.pool.Exec(ctx, markMaintenanceSQL, job); err != nil {
		return fmt.Errorf("mark maintenance: %w", mapErr(err))
	}
	return nil
}

// delivery_events has no index on at (insert throughput), but its id is a
// sequence, so id order is insertion order. The boundary is the first event
// newer than the cutoff, found by walking the primary key from the oldest,
// which reads only the rows about to be deleted; everything below it goes.
// An event's at is set by its writer, a few seconds at most before its
// insert, so the boundary is exact to within those seconds.
const eventsBoundarySQL = `
SELECT coalesce(
  (SELECT id FROM delivery_events WHERE at >= now() - $1::float8 * interval '1 second' ORDER BY id LIMIT 1),
  (SELECT coalesce(max(id), 0) + 1 FROM delivery_events))`

// EventsBoundary returns the ID below which every event is older than age.
func (s *Store) EventsBoundary(ctx context.Context, age time.Duration) (int64, error) {
	var id int64
	if err := s.pool.QueryRow(ctx, eventsBoundarySQL, age.Seconds()).Scan(&id); err != nil {
		return 0, fmt.Errorf("events boundary: %w", mapErr(err))
	}
	return id, nil
}

const deleteEventsSQL = `
DELETE FROM delivery_events
 WHERE id IN (SELECT id FROM delivery_events WHERE id < $1 ORDER BY id LIMIT $2)`

// DeleteEvents deletes up to batch events with id below boundary and returns
// how many it deleted.
func (s *Store) DeleteEvents(ctx context.Context, boundary int64, batch int) (int64, error) {
	tag, err := s.pool.Exec(ctx, deleteEventsSQL, boundary, batch)
	if err != nil {
		return 0, fmt.Errorf("delete events: %w", mapErr(err))
	}
	return tag.RowsAffected(), nil
}

// Index: pending_receipts_by_age. The reconciler drops unmatched receipts
// long before this; retention is the backstop if it isn't running.
const deleteReceiptsSQL = `
DELETE FROM pending_receipts
 WHERE id IN (SELECT id FROM pending_receipts
               WHERE received_at < now() - $1::float8 * interval '1 second'
               ORDER BY received_at LIMIT $2)`

// DeleteReceipts deletes up to batch parked receipts older than age.
func (s *Store) DeleteReceipts(ctx context.Context, age time.Duration, batch int) (int64, error) {
	tag, err := s.pool.Exec(ctx, deleteReceiptsSQL, age.Seconds(), batch)
	if err != nil {
		return 0, fmt.Errorf("delete receipts: %w", mapErr(err))
	}
	return tag.RowsAffected(), nil
}

// Index: notifications_response_held, which a cleared row leaves.
const clearResponsesSQL = `
UPDATE notifications SET response = NULL
 WHERE id IN (SELECT id FROM notifications
               WHERE response IS NOT NULL AND created_at < now() - $1::float8 * interval '1 second'
               ORDER BY created_at LIMIT $2)`

// ClearResponses drops the stored response of up to batch notifications
// older than age: the end of their idempotency window. A replay after it gets
// domain.ErrIdempotencyWindowExpired, never a second send.
func (s *Store) ClearResponses(ctx context.Context, age time.Duration, batch int) (int64, error) {
	tag, err := s.pool.Exec(ctx, clearResponsesSQL, age.Seconds(), batch)
	if err != nil {
		return 0, fmt.Errorf("clear responses: %w", mapErr(err))
	}
	return tag.RowsAffected(), nil
}
