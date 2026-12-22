package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// advanceSQL moves a delivery to $1 if the receipt is ahead of it (PLAN §14,
// A22). %s selects the row: by ID, or by (provider, provider_msg_id).
//
//   - Only rows a worker no longer owns move: SENT and the receipt states.
//     A receipt that beats the worker's outcome would otherwise be
//     overwritten by it; the caller parks it instead (A22).
//   - FAILED (an SMS delivery report) moves only SENT.
//   - Everything else moves only forward by rank, so receipts may arrive in
//     any order and any number of times. Timestamps of skipped ranks are
//     back-filled: a click implies an open and a delivery.
//
// The outer SELECT sees cur as it was before the update. Index: the pkey, or
// deliveries_provider_msg.
const advanceSQL = `
WITH cur AS (
  SELECT id, status FROM deliveries WHERE %s FOR UPDATE
), upd AS (
  UPDATE deliveries d SET
         status       = $1::text,
         delivered_at = CASE WHEN delivery_rank($1::text) BETWEEN 4 AND 6 THEN coalesce(d.delivered_at, now()) ELSE d.delivered_at END,
         opened_at    = CASE WHEN delivery_rank($1::text) BETWEEN 5 AND 6 THEN coalesce(d.opened_at, now())    ELSE d.opened_at    END,
         clicked_at   = CASE WHEN $1::text = 'CLICKED'                    THEN coalesce(d.clicked_at, now())   ELSE d.clicked_at   END,
         updated_at   = now()
    FROM cur
   WHERE d.id = cur.id
     AND cur.status IN ('SENT','DELIVERED','OPENED','CLICKED')
     AND (   ($1::text = 'FAILED' AND cur.status = 'SENT')
          OR ($1::text <> 'FAILED' AND delivery_rank(cur.status) < delivery_rank($1::text)))
  RETURNING d.id
)
SELECT (SELECT id FROM cur), (SELECT status FROM cur), EXISTS (SELECT 1 FROM upd)`

var (
	advanceByIDSQL  = fmt.Sprintf(advanceSQL, `id = $2`)
	advanceByMsgSQL = fmt.Sprintf(advanceSQL, `provider = $2 AND provider_msg_id = $3 LIMIT 1`)
)

const insertEventSQL = `
INSERT INTO delivery_events (delivery_id, type, provider, meta, at) VALUES ($1, $2, $3, $4, $5)`

// AdvanceByID applies a receipt for delivery id: moves its status to `to` if
// that is ahead (see advanceSQL), and always records ev unless the delivery
// doesn't exist.
func (s *Store) AdvanceByID(ctx context.Context, id uuid.UUID, to domain.Status, ev domain.Event) (domain.Advance, error) {
	return s.advance(ctx, advanceByIDSQL, []any{string(to), id}, ev)
}

// AdvanceByProviderMsg is AdvanceByID for receipts that carry only the
// provider's message ID (SMS delivery reports).
func (s *Store) AdvanceByProviderMsg(ctx context.Context, provider, msgID string, to domain.Status, ev domain.Event) (domain.Advance, error) {
	return s.advance(ctx, advanceByMsgSQL, []any{string(to), provider, msgID}, ev)
}

func (s *Store) advance(ctx context.Context, sql string, args []any, ev domain.Event) (domain.Advance, error) {
	var res domain.Advance
	err := s.WithTx(ctx, func(tx *Tx) error {
		id, r, err := tx.advanceRow(ctx, sql, args)
		if err != nil || r == domain.NotFound {
			res = r
			return err
		}
		res = r
		ev.DeliveryID = id
		return tx.insertEvent(ctx, ev)
	})
	if err != nil {
		return 0, err
	}
	return res, nil
}

// advanceRow runs an advance statement and says what it did. id is the
// delivery's, unless the result is NotFound.
func (tx *Tx) advanceRow(ctx context.Context, sql string, args []any) (uuid.UUID, domain.Advance, error) {
	var (
		id     *uuid.UUID
		before *string
		moved  bool
	)
	if err := tx.tx.QueryRow(ctx, sql, args...).Scan(&id, &before, &moved); err != nil {
		return uuid.Nil, 0, fmt.Errorf("advance delivery: %w", mapErr(err))
	}
	switch {
	case id == nil:
		return uuid.Nil, domain.NotFound, nil
	case moved:
		return *id, domain.Moved, nil
	case domain.Status(*before).Active():
		return *id, domain.NotYetSent, nil
	default:
		return *id, domain.NotAhead, nil
	}
}

func (tx *Tx) insertEvent(ctx context.Context, ev domain.Event) error {
	meta := ev.Meta
	if meta == nil {
		meta = map[string]any{}
	}
	b, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("event meta: %w", err)
	}
	at := ev.At
	if at.IsZero() {
		at = time.Now()
	}
	if _, err := tx.tx.Exec(ctx, insertEventSQL, ev.DeliveryID, string(ev.Type), nullIfEmpty(ev.Provider), b, at); err != nil {
		return fmt.Errorf("insert event: %w", mapErr(err))
	}
	return nil
}

const parkSQL = `
INSERT INTO pending_receipts (provider, delivery_id, provider_msg_id, event, payload, received_at)
VALUES ($1, $2, $3, $4, $5, $6)`

// parkedPayload is what the reconciler (Day 7) needs to replay a receipt.
type parkedPayload struct {
	To       domain.Status   `json:"to"`
	Meta     map[string]any  `json:"meta,omitempty"`
	At       time.Time       `json:"at"`
	Raw      json.RawMessage `json:"raw,omitempty"`
	Recorded bool            `json:"recorded,omitempty"` // the event is already in the timeline
}

// Park stores a receipt that arrived before the worker's outcome (A22), for
// the reconciler to apply later.
func (s *Store) Park(ctx context.Context, r domain.PendingReceipt) error {
	var deliveryID *uuid.UUID
	if r.DeliveryID != uuid.Nil {
		deliveryID = &r.DeliveryID
	}
	if deliveryID == nil && r.ProviderMsgID == "" {
		return &domain.ValidationError{Field: "receipt", Msg: "needs a delivery ID or a provider message ID"}
	}
	received := r.ReceivedAt
	if received.IsZero() {
		received = time.Now()
	}
	payload, err := json.Marshal(parkedPayload{
		To: r.To, Meta: r.Event.Meta, At: r.Event.At, Raw: r.Payload, Recorded: r.EventRecorded,
	})
	if err != nil {
		return fmt.Errorf("park receipt: %w", err)
	}
	if _, err := s.pool.Exec(ctx, parkSQL, r.Provider, deliveryID, nullIfEmpty(r.ProviderMsgID),
		string(r.Event.Type), payload, received); err != nil {
		return fmt.Errorf("park receipt: %w", mapErr(err))
	}
	return nil
}

// Index: deliveries_pkey, notifications_pkey, categories_pkey, users_pkey.
const unsubscribeTargetSQL = `
SELECT d.user_id, d.channel, n.category, c.mandatory, EXISTS (SELECT 1 FROM users u WHERE u.id = d.user_id)
  FROM deliveries d
  JOIN notifications n ON n.id = d.notification_id
  JOIN categories c ON c.name = n.category
 WHERE d.id = $1`

const optOutSQL = `
INSERT INTO user_preferences (user_id, category, channel, enabled) VALUES ($1, $2, $3, false)
ON CONFLICT (user_id, category, channel) DO UPDATE SET enabled = false, updated_at = now()`

// Unsubscribe turns off the delivery's (category, channel) for its user and
// records ev, in one transaction. It is idempotent. A mandatory category is
// refused with a ValidationError: its emails carry no unsubscribe link, but a
// valid token for one must still do nothing. A deleted user has nothing to
// unsubscribe; the event is still recorded.
func (s *Store) Unsubscribe(ctx context.Context, deliveryID uuid.UUID, ev domain.Event) error {
	return s.WithTx(ctx, func(tx *Tx) error {
		var (
			userID, channel, category string
			mandatory, userExists     bool
		)
		err := tx.tx.QueryRow(ctx, unsubscribeTargetSQL, deliveryID).Scan(&userID, &channel, &category, &mandatory, &userExists)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("unsubscribe: %w", mapErr(err))
		}
		if mandatory {
			return &domain.ValidationError{Field: "category", Msg: fmt.Sprintf("%s notifications can't be unsubscribed from", category)}
		}
		if !domain.Channel(channel).Deliverable() {
			return &domain.ValidationError{Field: "channel", Msg: "nothing to unsubscribe from"}
		}
		if userExists {
			if _, err := tx.tx.Exec(ctx, optOutSQL, userID, category, channel); err != nil {
				return fmt.Errorf("unsubscribe: %w", mapErr(err))
			}
		}
		ev.DeliveryID = deliveryID
		if ev.Meta == nil {
			ev.Meta = map[string]any{}
		}
		ev.Meta["category"], ev.Meta["channel"] = category, channel
		return tx.insertEvent(ctx, ev)
	})
}
