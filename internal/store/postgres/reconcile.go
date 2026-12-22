package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Index: pending_receipts_by_age. SKIP LOCKED lets reconcilers on several
// workers share the table without taking the same rows.
const pendingSQL = `
SELECT id, provider, delivery_id, provider_msg_id, event, payload, received_at
  FROM pending_receipts
 ORDER BY received_at
 LIMIT $1
   FOR UPDATE SKIP LOCKED`

const (
	deletePendingSQL = `DELETE FROM pending_receipts WHERE id = $1`
	bumpPendingSQL   = `UPDATE pending_receipts SET attempts = attempts + 1 WHERE id = $1`
)

type pendingRow struct {
	id         int64
	provider   string
	deliveryID *uuid.UUID
	msgID      *string
	event      string
	payload    []byte
	receivedAt time.Time
}

// ReconcilePending applies up to batch parked receipts (A22), in one
// transaction:
//
//   - matched and moved, or already ahead: deleted. The event is recorded now
//     if it wasn't when the receipt was parked (a DLR that beat the
//     provider message ID).
//   - still owned by a worker, or still unmatched: attempts + 1, kept; past
//     maxAge, deleted and counted as dropped.
func (s *Store) ReconcilePending(ctx context.Context, batch int, maxAge time.Duration) (domain.ReconcileStats, error) {
	stats := domain.ReconcileStats{Dropped: map[string]int{}}
	err := s.WithTx(ctx, func(tx *Tx) error {
		pending, err := tx.pending(ctx, batch)
		if err != nil {
			return err
		}
		stats.Seen = len(pending)
		for _, p := range pending {
			applied, err := tx.reconcileOne(ctx, p)
			if err != nil {
				return err
			}
			switch {
			case applied:
				stats.Applied++
				_, err = tx.tx.Exec(ctx, deletePendingSQL, p.id)
			case time.Since(p.receivedAt) > maxAge:
				stats.Dropped[p.provider]++
				_, err = tx.tx.Exec(ctx, deletePendingSQL, p.id)
			default:
				_, err = tx.tx.Exec(ctx, bumpPendingSQL, p.id)
			}
			if err != nil {
				return fmt.Errorf("reconcile receipt %d: %w", p.id, mapErr(err))
			}
		}
		return nil
	})
	if err != nil {
		return domain.ReconcileStats{}, err
	}
	return stats, nil
}

func (tx *Tx) pending(ctx context.Context, batch int) ([]pendingRow, error) {
	rows, err := tx.tx.Query(ctx, pendingSQL, batch)
	if err != nil {
		return nil, fmt.Errorf("read parked receipts: %w", mapErr(err))
	}
	defer rows.Close()
	var out []pendingRow
	for rows.Next() {
		var p pendingRow
		if err := rows.Scan(&p.id, &p.provider, &p.deliveryID, &p.msgID, &p.event, &p.payload, &p.receivedAt); err != nil {
			return nil, fmt.Errorf("read parked receipts: %w", mapErr(err))
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read parked receipts: %w", mapErr(err))
	}
	return out, nil
}

// reconcileOne applies one parked receipt and reports whether it is done
// with (moved, or already ahead).
func (tx *Tx) reconcileOne(ctx context.Context, p pendingRow) (bool, error) {
	var pl parkedPayload
	if err := json.Unmarshal(p.payload, &pl); err != nil {
		// Unreadable: nothing will ever apply it. Done with, not an error
		// that would block the batch for ever.
		return true, nil //nolint:nilerr // a corrupt row is dropped, not retried
	}
	var (
		id  uuid.UUID
		res domain.Advance
		err error
	)
	if p.deliveryID != nil {
		id, res, err = tx.advanceRow(ctx, advanceByIDSQL, []any{string(pl.To), *p.deliveryID})
	} else {
		msgID := ""
		if p.msgID != nil {
			msgID = *p.msgID
		}
		id, res, err = tx.advanceRow(ctx, advanceByMsgSQL, []any{string(pl.To), p.provider, msgID})
	}
	if err != nil {
		return false, err
	}
	if res == domain.NotFound {
		return false, nil
	}
	if !pl.Recorded {
		ev := domain.Event{DeliveryID: id, Type: domain.EventType(p.event), Provider: p.provider, Meta: pl.Meta, At: pl.At}
		if err := tx.insertEvent(ctx, ev); err != nil {
			return false, err
		}
		// Recorded once; a later pass that finds the row still owned by a
		// worker must not record it again.
		if res == domain.NotYetSent {
			pl.Recorded = true
			b, err := json.Marshal(pl)
			if err != nil {
				return false, fmt.Errorf("reconcile receipt %d: %w", p.id, err)
			}
			if _, err := tx.tx.Exec(ctx, `UPDATE pending_receipts SET payload = $2 WHERE id = $1`, p.id, b); err != nil {
				return false, fmt.Errorf("reconcile receipt %d: %w", p.id, mapErr(err))
			}
		}
	}
	return res == domain.Moved || res == domain.NotAhead, nil
}
