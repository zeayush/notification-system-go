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

// Index: notifications_client_id_idempotency_key_key (the UNIQUE constraint).
const findByIdempotencyKeySQL = `
SELECT request_hash, response FROM notifications WHERE client_id = $1 AND idempotency_key = $2`

// FindByIdempotencyKey returns what the earlier request with this key stored.
// found is false if there is none.
func (s *Store) FindByIdempotencyKey(ctx context.Context, clientID uuid.UUID, key string) (domain.IdempotencyRecord, bool, error) {
	return findByIdempotencyKey(ctx, s.pool, clientID, key)
}

func findByIdempotencyKey(ctx context.Context, q querier, clientID uuid.UUID, key string) (domain.IdempotencyRecord, bool, error) {
	var hash, response []byte
	err := q.QueryRow(ctx, findByIdempotencyKeySQL, clientID, key).Scan(&hash, &response)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.IdempotencyRecord{}, false, nil
	}
	if err != nil {
		return domain.IdempotencyRecord{}, false, fmt.Errorf("find by idempotency key: %w", mapErr(err))
	}
	rec := domain.IdempotencyRecord{Response: response}
	if len(hash) != len(rec.RequestHash) {
		return domain.IdempotencyRecord{}, false, fmt.Errorf("find by idempotency key: request_hash is %d bytes, want %d",
			len(hash), len(rec.RequestHash))
	}
	copy(rec.RequestHash[:], hash)
	return rec, true, nil
}

// ON CONFLICT DO NOTHING with no target would also swallow a primary-key
// collision; naming the constraint's columns keeps that a loud error.
// Index: notifications_client_id_idempotency_key_key.
const insertNotificationSQL = `
INSERT INTO notifications
  (id, client_id, type, idempotency_key, request_hash, template_key, template_version, category,
   priority, channels, data, audience, status, send_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::text[], $11::jsonb, $12::jsonb, $13, $14, $15)
ON CONFLICT (client_id, idempotency_key) DO NOTHING
RETURNING created_at`

// InsertNotification inserts n and sets n.CreatedAt. If another notification
// already holds (client, idempotency key), it inserts nothing and returns
// inserted = false and that notification's record.
//
// Concurrency: when two transactions insert the same key, the second one's
// INSERT waits on the first's uncommitted unique-index entry. If the first
// commits, the second inserts nothing, and the follow-up SELECT (a new
// statement, so a new snapshot under READ COMMITTED) sees the committed row,
// including the response written in that same transaction. If the first rolls
// back, the second insert goes ahead. Either way exactly one row exists, with
// no application locking.
func (t *Tx) InsertNotification(ctx context.Context, n *domain.Notification) (bool, domain.IdempotencyRecord, error) {
	var channels []string // nil → NULL: "the template's defaults"
	if n.Channels != nil {
		channels = channelStrings(n.Channels)
	}
	data := n.Data
	if data == nil {
		data = map[string]any{}
	}
	var audience any // untyped nil → NULL; a typed nil pointer would encode as JSON null
	if n.Audience != nil {
		audience = encodeAudience(*n.Audience)
	}

	err := t.tx.QueryRow(ctx, insertNotificationSQL,
		n.ID, n.ClientID, string(n.Type), n.IdempotencyKey, n.RequestHash[:], n.TemplateKey, n.TemplateVersion,
		n.Category, string(n.Priority), channels, data, audience, string(n.Status), n.SendAt, n.ExpiresAt,
	).Scan(&n.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) { // the conflict: DO NOTHING returns no row
		rec, found, err := findByIdempotencyKey(ctx, t.tx, n.ClientID, n.IdempotencyKey)
		if err != nil {
			return false, domain.IdempotencyRecord{}, err
		}
		if !found { // can't happen: the conflicting row is committed and rows are never deleted
			return false, domain.IdempotencyRecord{}, errors.New("insert notification: conflicting row not found")
		}
		return false, rec, nil
	}
	if err != nil {
		return false, domain.IdempotencyRecord{}, fmt.Errorf("insert notification: %w", mapErr(err))
	}
	return true, domain.IdempotencyRecord{}, nil
}

// audienceJSON is the stored form of a broadcast audience. The domain carries no
// struct tags, so the column's shape is defined here, next to the SQL.
type audienceJSON struct {
	All     bool              `json:"all,omitempty"`
	Attrs   map[string]string `json:"attrs,omitempty"`
	UserIDs []string          `json:"user_ids,omitempty"`
}

func encodeAudience(a domain.Audience) audienceJSON {
	return audienceJSON{All: a.All, Attrs: a.Attrs, UserIDs: a.UserIDs}
}

// Index: notifications_pkey.
const saveResponseSQL = `UPDATE notifications SET response = $2 WHERE id = $1`

// SaveResponse stores the response body to replay for n's idempotency key. It
// runs in the transaction that inserted the notification, so a replay never
// finds a notification without its response. Errors: domain.ErrNotFound.
func (t *Tx) SaveResponse(ctx context.Context, id uuid.UUID, body []byte) error {
	tag, err := t.tx.Exec(ctx, saveResponseSQL, id, body)
	if err != nil {
		return fmt.Errorf("save response: %w", mapErr(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("save response: %w", domain.ErrNotFound)
	}
	return nil
}

// Data, the hash and the stored response are left out: the timeline doesn't
// show them, and data can be 32 KB.
// A13: $2 is the caller's client ID, or NULL for an admin, who sees every
// client's notifications. Another client's notification is a miss (404), not
// a 403, so IDs can't be probed.
// Index: notifications_pkey.
const getNotificationSQL = `
SELECT id, client_id, type, idempotency_key, template_key, template_version, category, priority,
       channels, status, send_at, expires_at, created_at
FROM notifications
WHERE id = $1 AND ($2::uuid IS NULL OR client_id = $2)`

// GetNotification returns the notification. clientID nil means an admin caller
// (no tenancy filter). Errors: domain.ErrNotFound, also for another client's
// notification (A13).
func (s *Store) GetNotification(ctx context.Context, id uuid.UUID, clientID *uuid.UUID) (domain.Notification, error) {
	var (
		n                     domain.Notification
		typ, priority, status string
		channels              []string
	)
	err := s.pool.QueryRow(ctx, getNotificationSQL, id, clientID).Scan(
		&n.ID, &n.ClientID, &typ, &n.IdempotencyKey, &n.TemplateKey, &n.TemplateVersion, &n.Category, &priority,
		&channels, &status, &n.SendAt, &n.ExpiresAt, &n.CreatedAt)
	if err != nil {
		return domain.Notification{}, fmt.Errorf("get notification: %w", mapErr(err))
	}
	n.Type = domain.NotificationType(typ)
	n.Priority = domain.Priority(priority)
	n.Status = domain.NotificationStatus(status)
	if channels != nil {
		n.Channels = toChannels(channels)
	}
	return n, nil
}

// Events come back as one JSON array per delivery, so the timeline is one
// round trip however many events there are. A transactional notification has
// at most four deliveries and a few events each; broadcasts never come here
// (the handler sends them to /v1/broadcasts/{id}).
// Index: deliveries_progress (prefix notification_id); delivery_events_by_delivery.
const timelineSQL = `
SELECT d.id, d.notification_id, d.user_id, d.channel, d.priority, d.status, coalesce(d.skip_reason, ''),
       coalesce(d.address, ''), d.attempts, d.max_attempts, d.next_attempt_at, d.enqueued_at,
       coalesce(d.provider, ''), coalesce(d.last_error, ''), d.created_at, d.updated_at,
       coalesce((SELECT json_agg(json_build_object(
                          'type', e.type, 'provider', coalesce(e.provider, ''), 'meta', e.meta, 'at', e.at)
                        ORDER BY e.at, e.id)
                 FROM delivery_events e WHERE e.delivery_id = d.id), '[]')
FROM deliveries d
WHERE d.notification_id = $1
ORDER BY d.created_at, d.id`

// eventJSON is one element of timelineSQL's event array.
type eventJSON struct {
	Type     string         `json:"type"`
	Provider string         `json:"provider"`
	Meta     map[string]any `json:"meta"`
	At       time.Time      `json:"at"`
}

// NotificationTimeline returns the notification's deliveries, oldest first,
// each with its events in order. The caller has already checked tenancy with
// GetNotification.
func (s *Store) NotificationTimeline(ctx context.Context, notificationID uuid.UUID) ([]domain.DeliveryView, error) {
	rows, err := s.pool.Query(ctx, timelineSQL, notificationID)
	if err != nil {
		return nil, fmt.Errorf("notification timeline: %w", mapErr(err))
	}
	defer rows.Close()

	var out []domain.DeliveryView
	for rows.Next() {
		var (
			v                                     domain.DeliveryView
			channel, priority, status, skipReason string
			events                                []eventJSON
		)
		if err := rows.Scan(&v.ID, &v.NotificationID, &v.UserID, &channel, &priority, &status, &skipReason,
			&v.Address, &v.Attempts, &v.MaxAttempts, &v.NextAttemptAt, &v.EnqueuedAt,
			&v.Provider, &v.LastError, &v.CreatedAt, &v.UpdatedAt, &events); err != nil {
			return nil, fmt.Errorf("notification timeline: %w", mapErr(err))
		}
		v.Channel = domain.Channel(channel)
		v.Priority = domain.Priority(priority)
		v.Status = domain.Status(status)
		v.SkipReason = domain.SkipReason(skipReason)
		v.Events = make([]domain.Event, len(events))
		for i, e := range events {
			v.Events[i] = domain.Event{
				DeliveryID: v.ID, Type: domain.EventType(e.Type), Provider: e.Provider, Meta: e.Meta, At: e.At,
			}
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("notification timeline: %w", mapErr(err))
	}
	return out, nil
}
