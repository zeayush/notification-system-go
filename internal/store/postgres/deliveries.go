package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// One statement for all rows, however many: each column is sent as one array.
// enqueued_at stays NULL until the IDs are in Redis (MarkEnqueued).
const insertDeliveriesSQL = `
INSERT INTO deliveries
  (id, notification_id, user_id, channel, priority, status, skip_reason, address, max_attempts, next_attempt_at)
SELECT * FROM unnest($1::uuid[], $2::uuid[], $3::text[], $4::text[], $5::text[], $6::text[],
                     $7::text[], $8::text[], $9::int[], $10::timestamptz[])`

// InsertDeliveries inserts ds in one statement. Attempts, timestamps other than
// NextAttemptAt, and the lease are the schema's defaults.
func (t *Tx) InsertDeliveries(ctx context.Context, ds []domain.Delivery) error {
	if len(ds) == 0 {
		return nil
	}
	n := len(ds)
	ids, notifs := make([]uuid.UUID, n), make([]uuid.UUID, n)
	users, chans, prios, statuses := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	// Nullable columns need nullable elements: a []string would store '' where
	// NULL is meant.
	reasons, addrs := make([]*string, n), make([]*string, n)
	maxAttempts, next := make([]int, n), make([]time.Time, n)
	for i, d := range ds {
		ids[i], notifs[i], users[i] = d.ID, d.NotificationID, d.UserID
		chans[i], prios[i], statuses[i] = string(d.Channel), string(d.Priority), string(d.Status)
		reasons[i], addrs[i] = nullIfEmpty(string(d.SkipReason)), nullIfEmpty(d.Address)
		maxAttempts[i], next[i] = d.MaxAttempts, d.NextAttemptAt
	}
	_, err := t.tx.Exec(ctx, insertDeliveriesSQL,
		ids, notifs, users, chans, prios, statuses, reasons, addrs, maxAttempts, next)
	if err != nil {
		return fmt.Errorf("insert deliveries: %w", mapErr(err))
	}
	return nil
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Everything the preference decision needs, in one round trip. enabled is the
// effective value per channel for the category: the user's override, else the
// default. A channel without a default row is absent (internal/prefs treats
// that as disabled). Mandatory categories are applied by prefs, not here.
// Indexes: users_pkey; devices_active_by_user; user_preferences_pkey;
// suppressions_pkey; category_defaults_pkey.
const recipientStateSQL = `
SELECT coalesce(u.email, ''), coalesce(u.phone_e164, ''),
       (SELECT count(*) FROM devices d WHERE d.user_id = u.id AND d.disabled_at IS NULL),
       coalesce((SELECT jsonb_object_agg(cd.channel, coalesce(up.enabled, cd.enabled))
                 FROM category_defaults cd
                 LEFT JOIN user_preferences up
                        ON up.user_id = u.id AND up.category = cd.category AND up.channel = cd.channel
                 WHERE cd.category = $2), '{}'),
       EXISTS (SELECT 1 FROM suppressions s WHERE s.channel = 'email' AND s.address = u.email),
       EXISTS (SELECT 1 FROM suppressions s WHERE s.channel = 'sms' AND s.address = u.phone_e164)
FROM users u
WHERE u.id = $1`

// RecipientState loads what internal/prefs needs to decide userID's channels
// for category. PhoneInvalid is left false: only the caller knows the request.
// Errors: domain.ErrNotFound if the user doesn't exist.
func (t *Tx) RecipientState(ctx context.Context, userID, category string) (domain.RecipientState, error) {
	var (
		st                 domain.RecipientState
		devices            int64
		emailSupp, smsSupp bool
	)
	err := t.tx.QueryRow(ctx, recipientStateSQL, userID, category).Scan(
		&st.Email, &st.Phone, &devices, &st.Enabled, &emailSupp, &smsSupp)
	if err != nil {
		return domain.RecipientState{}, fmt.Errorf("recipient state: %w", mapErr(err))
	}
	st.ActiveDevices = int(devices)
	st.Suppressed = map[domain.Channel]bool{domain.ChannelEmail: emailSupp, domain.ChannelSMS: smsSupp}
	return st, nil
}

// "AND enqueued_at IS NULL" keeps the first time: a sweeper re-add after a
// slow MarkEnqueued must not make the row look freshly enqueued.
// Index: deliveries_pkey.
const markEnqueuedSQL = `
UPDATE deliveries SET enqueued_at = now(), updated_at = now()
WHERE id = ANY($1) AND enqueued_at IS NULL`

// MarkEnqueued records that ids are in Redis. Best effort by design: if it
// fails, the sweeper's rule R1 re-adds the IDs, and a duplicate stream entry
// is harmless because the claim is idempotent.
func (s *Store) MarkEnqueued(ctx context.Context, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	if _, err := s.pool.Exec(ctx, markEnqueuedSQL, ids); err != nil {
		return fmt.Errorf("mark enqueued: %w", mapErr(err))
	}
	return nil
}

// MaxUserDeliveriesPage bounds one page of a user's delivery history.
const MaxUserDeliveriesPage = 200

// Keyset pagination, newest first: (created_at, id) < cursor is stable while
// new rows arrive, unlike OFFSET. A13: $2 limits the history to the calling
// client's notifications; NULL (admin) sees all.
// Index: deliveries_user (user_id, created_at DESC); the join is by
// notifications_pkey.
const userDeliveriesSQL = `
SELECT d.id, d.notification_id, d.user_id, d.channel, d.priority, d.status, coalesce(d.skip_reason, ''),
       coalesce(d.address, ''), d.attempts, d.max_attempts, d.next_attempt_at, d.enqueued_at, d.created_at
FROM deliveries d
JOIN notifications n ON n.id = d.notification_id
WHERE d.user_id = $1
  AND ($2::uuid IS NULL OR n.client_id = $2)
  AND ($3::timestamptz IS NULL OR (d.created_at, d.id) < ($3::timestamptz, $4::uuid))
ORDER BY d.created_at DESC, d.id DESC
LIMIT $5`

// UserDeliveries returns up to limit of the user's deliveries, newest first,
// strictly before the cursor (nil: from the newest). clientID nil means an
// admin caller. A user with no deliveries, or no such user, gives an empty
// page: history outlives the user (A12). limit is clamped to
// [1, MaxUserDeliveriesPage].
func (s *Store) UserDeliveries(ctx context.Context, userID string, clientID *uuid.UUID,
	before *domain.DeliveryCursor, limit int,
) ([]domain.Delivery, error) {
	limit = max(1, min(limit, MaxUserDeliveriesPage))
	var (
		at *time.Time
		id *uuid.UUID
	)
	if before != nil {
		at, id = &before.CreatedAt, &before.ID
	}
	rows, err := s.pool.Query(ctx, userDeliveriesSQL, userID, clientID, at, id, limit)
	if err != nil {
		return nil, fmt.Errorf("user deliveries: %w", mapErr(err))
	}
	defer rows.Close()

	out := []domain.Delivery{}
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, fmt.Errorf("user deliveries: %w", mapErr(err))
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("user deliveries: %w", mapErr(err))
	}
	return out, nil
}

func scanDelivery(row pgx.Row) (domain.Delivery, error) {
	var (
		d                                     domain.Delivery
		channel, priority, status, skipReason string
	)
	err := row.Scan(&d.ID, &d.NotificationID, &d.UserID, &channel, &priority, &status, &skipReason,
		&d.Address, &d.Attempts, &d.MaxAttempts, &d.NextAttemptAt, &d.EnqueuedAt, &d.CreatedAt)
	if err != nil {
		return domain.Delivery{}, fmt.Errorf("scan delivery: %w", err)
	}
	d.Channel = domain.Channel(channel)
	d.Priority = domain.Priority(priority)
	d.Status = domain.Status(status)
	d.SkipReason = domain.SkipReason(skipReason)
	return d, nil
}
