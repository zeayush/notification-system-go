package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Postgres is the dead-letter store (PLAN §10 "Redrive"): a FAILED row is
// the dead letter, with its last error, provider and attempt count.

// MaxDeadLettersPage bounds one page of GET /admin/deliveries.
const MaxDeadLettersPage = 200

// Newest first by (updated_at, id), the deliveries_failed index's key.
const deadLettersSQL = `
SELECT id, notification_id, user_id, channel, priority, status, coalesce(skip_reason, ''),
       coalesce(address, ''), attempts, max_attempts, next_attempt_at, enqueued_at, created_at,
       coalesce(provider, ''), coalesce(last_error, ''), updated_at
  FROM deliveries
 WHERE status = 'FAILED'
   AND ($1::text IS NULL OR channel = $1)
   AND ($2::timestamptz IS NULL OR updated_at >= $2)
   AND ($3::timestamptz IS NULL OR (updated_at, id) < ($3::timestamptz, $4::uuid))
 ORDER BY updated_at DESC, id DESC
 LIMIT $5`

// DeadLetters returns FAILED deliveries, newest failure first, strictly
// before the cursor (whose CreatedAt holds the row's updated_at). channel ""
// means every channel; since nil means no lower bound. limit is clamped to
// [1, MaxDeadLettersPage].
func (s *Store) DeadLetters(ctx context.Context, channel domain.Channel, since *time.Time,
	before *domain.DeliveryCursor, limit int,
) ([]domain.DeliveryView, error) {
	limit = max(1, min(limit, MaxDeadLettersPage))
	var (
		ch *string
		at *time.Time
		id *uuid.UUID
	)
	if channel != "" {
		c := string(channel)
		ch = &c
	}
	if before != nil {
		at, id = &before.CreatedAt, &before.ID
	}
	rows, err := s.pool.Query(ctx, deadLettersSQL, ch, since, at, id, limit)
	if err != nil {
		return nil, fmt.Errorf("dead letters: %w", mapErr(err))
	}
	defer rows.Close()

	out := []domain.DeliveryView{}
	for rows.Next() {
		var (
			v                                     domain.DeliveryView
			channel, priority, status, skipReason string
		)
		if err := rows.Scan(&v.ID, &v.NotificationID, &v.UserID, &channel, &priority, &status, &skipReason,
			&v.Address, &v.Attempts, &v.MaxAttempts, &v.NextAttemptAt, &v.EnqueuedAt, &v.CreatedAt,
			&v.Provider, &v.LastError, &v.UpdatedAt); err != nil {
			return nil, fmt.Errorf("dead letters: %w", mapErr(err))
		}
		v.Channel, v.Priority = domain.Channel(channel), domain.Priority(priority)
		v.Status, v.SkipReason = domain.Status(status), domain.SkipReason(skipReason)
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("dead letters: %w", mapErr(err))
	}
	return out, nil
}

// attempts is not reset: it is the fencing token (A1), and setting it back
// would let a long-stalled worker's old outcome match a new attempt. Instead
// max_attempts grows by its old value, so the redrive gets a full set of
// attempts. The event rides in the same statement.
const redriveSQL = `
WITH r AS (
  UPDATE deliveries
     SET status = 'PENDING', max_attempts = attempts + max_attempts, next_attempt_at = now(),
         enqueued_at = NULL, locked_until = NULL, last_error = NULL, updated_at = now()
   WHERE id = $1 AND status = 'FAILED'
  RETURNING id, channel, priority, status, next_attempt_at, attempts
), ev AS (
  INSERT INTO delivery_events (delivery_id, type, meta)
  SELECT id, 'redriven', jsonb_build_object('after_attempts', attempts) FROM r
)
SELECT id, channel, priority, status, next_attempt_at, true FROM r`

// Redrive moves a FAILED delivery back to PENDING, due now, and returns it
// for enqueueing. Like any delivery it re-checks preferences and expiry at
// claim time, so a redriven expired OTP ends EXPIRED, not late.
//
// Errors: domain.ErrNotFound if there is no such delivery, domain.ErrConflict
// if it isn't FAILED.
func (s *Store) Redrive(ctx context.Context, id uuid.UUID) (domain.QueuedRef, error) {
	refs, err := s.queued(ctx, "redrive", redriveSQL, id)
	if err != nil {
		return domain.QueuedRef{}, err
	}
	if len(refs) == 1 {
		return refs[0], nil
	}
	var status string
	err = s.pool.QueryRow(ctx, `SELECT status FROM deliveries WHERE id = $1`, id).Scan(&status)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return domain.QueuedRef{}, fmt.Errorf("redrive: %w", domain.ErrNotFound)
	case err != nil:
		return domain.QueuedRef{}, fmt.Errorf("redrive: %w", mapErr(err))
	}
	return domain.QueuedRef{}, fmt.Errorf("redrive: delivery is %s, not FAILED: %w", status, domain.ErrConflict)
}
