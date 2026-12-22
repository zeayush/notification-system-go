package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Statuses, fenced by the attempt number (A1): an outcome applies only if the
// row is still SENDING under the same claim. A worker whose lease expired and
// whose row was claimed again matches nothing here.
//
// enqueued_at = now() for RETRY because the writer ZADDed the retry before
// this commit (A6), so R1 must not treat the row as never enqueued.
//
// Index: deliveries_pkey.
const applyOutcomesSQL = `
UPDATE deliveries d SET
       status          = u.status,
       skip_reason     = u.skip_reason,
       provider        = coalesce(u.provider, d.provider),
       provider_msg_id = coalesce(u.provider_msg_id, d.provider_msg_id),
       next_attempt_at = coalesce(u.next_attempt_at, d.next_attempt_at),
       last_error      = u.last_error,
       sent_at         = CASE WHEN u.status = 'SENT' THEN now() ELSE d.sent_at END,
       enqueued_at     = CASE WHEN u.status = 'RETRY' THEN now() ELSE d.enqueued_at END,
       locked_until    = NULL,
       updated_at      = now()
  FROM unnest($1::uuid[], $2::int[], $3::text[], $4::text[], $5::text[], $6::text[],
              $7::timestamptz[], $8::text[])
       AS u(id, attempt, status, skip_reason, provider, provider_msg_id, next_attempt_at, last_error)
 WHERE d.id = u.id AND d.status = 'SENDING' AND d.attempts = u.attempt
RETURNING d.id`

// No foreign key on delivery_events (insert throughput), so this never fails
// on a missing delivery.
const insertEventsSQL = `
INSERT INTO delivery_events (delivery_id, type, provider, meta, at)
SELECT * FROM unnest($1::uuid[], $2::text[], $3::text[], $4::jsonb[], $5::timestamptz[])`

// A dead token is dead whoever reports it, so this applies to stale outcomes
// too. Index: devices_token_key.
const disableTokensSQL = `
UPDATE devices SET disabled_at = now(), disabled_reason = 'unregistered'
 WHERE token = ANY($1::text[]) AND disabled_at IS NULL`

// Likewise for an address a provider called invalid. Index: deliveries_pkey;
// suppressions_pkey for the conflict.
const suppressSQL = `
INSERT INTO suppressions (channel, address, reason)
SELECT channel, address, 'invalid' FROM deliveries
 WHERE id = ANY($1::uuid[]) AND address IS NOT NULL AND channel IN ('email','sms')
ON CONFLICT (channel, address) DO NOTHING`

// ApplyOutcomes persists outs in one transaction and returns the IDs whose
// status changed. An outcome that lost its fencing check (A1) changes no
// status; its events are still stored, retyped as stale_outcome with the
// original type in meta, so lease-expiry duplicates are counted, not guessed.
// Token disables and suppressions apply either way.
//
// LastError is stored as given; the caller scrubs and truncates it.
func (s *Store) ApplyOutcomes(ctx context.Context, outs []domain.Outcome) ([]uuid.UUID, error) {
	if len(outs) == 0 {
		return nil, nil
	}
	seen := make(map[uuid.UUID]bool, len(outs))
	for _, o := range outs {
		// UPDATE … FROM with a duplicate key applies an arbitrary one of them.
		if seen[o.DeliveryID] {
			return nil, fmt.Errorf("apply outcomes: delivery %s appears twice in one batch", o.DeliveryID)
		}
		seen[o.DeliveryID] = true
	}

	var applied []uuid.UUID
	err := s.WithTx(ctx, func(tx *Tx) error {
		var err error
		if applied, err = updateStatuses(ctx, tx, outs); err != nil {
			return err
		}
		ok := make(map[uuid.UUID]bool, len(applied))
		for _, id := range applied {
			ok[id] = true
		}
		if err := insertEvents(ctx, tx, outs, ok); err != nil {
			return err
		}
		var tokens []string
		var suppress []uuid.UUID
		for _, o := range outs {
			tokens = append(tokens, o.DisableTokens...)
			if o.Suppress {
				suppress = append(suppress, o.DeliveryID)
			}
		}
		if len(tokens) > 0 {
			if _, err := tx.tx.Exec(ctx, disableTokensSQL, tokens); err != nil {
				return fmt.Errorf("disable tokens: %w", mapErr(err))
			}
		}
		if len(suppress) > 0 {
			if _, err := tx.tx.Exec(ctx, suppressSQL, suppress); err != nil {
				return fmt.Errorf("suppress addresses: %w", mapErr(err))
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return applied, nil
}

func updateStatuses(ctx context.Context, tx *Tx, outs []domain.Outcome) ([]uuid.UUID, error) {
	n := len(outs)
	ids, attempts := make([]uuid.UUID, n), make([]int, n)
	statuses := make([]string, n)
	reasons, providers, msgIDs, lastErrs := make([]*string, n), make([]*string, n), make([]*string, n), make([]*string, n)
	next := make([]*time.Time, n)
	for i, o := range outs {
		ids[i], attempts[i], statuses[i] = o.DeliveryID, o.Attempt, string(o.Next)
		reasons[i] = nullIfEmpty(string(o.SkipReason))
		providers[i], msgIDs[i] = nullIfEmpty(o.Provider), nullIfEmpty(o.ProviderMsgID)
		lastErrs[i] = nullIfEmpty(o.LastError)
		if o.Next == domain.StatusRetry {
			next[i] = &outs[i].NextAttemptAt
		}
	}
	rows, err := tx.tx.Query(ctx, applyOutcomesSQL, ids, attempts, statuses, reasons, providers, msgIDs, next, lastErrs)
	if err != nil {
		return nil, fmt.Errorf("apply outcomes: %w", mapErr(err))
	}
	defer rows.Close()
	var applied []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("apply outcomes: %w", mapErr(err))
		}
		applied = append(applied, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("apply outcomes: %w", mapErr(err))
	}
	return applied, nil
}

// insertEvents writes every outcome's events. Those of outcomes that weren't
// applied become stale_outcome, with the intended type in meta["type"]; an
// unapplied outcome without events still leaves one stale_outcome record.
func insertEvents(ctx context.Context, tx *Tx, outs []domain.Outcome, applied map[uuid.UUID]bool) error {
	var (
		ids       []uuid.UUID
		types     []string
		providers []*string
		metas     [][]byte
		ats       []time.Time
	)
	add := func(id uuid.UUID, typ domain.EventType, provider string, meta map[string]any, at time.Time) error {
		if meta == nil {
			meta = map[string]any{}
		}
		b, err := json.Marshal(meta)
		if err != nil {
			return fmt.Errorf("event meta for %s: %w", id, err)
		}
		if at.IsZero() {
			at = time.Now()
		}
		ids, types, providers = append(ids, id), append(types, string(typ)), append(providers, nullIfEmpty(provider))
		metas, ats = append(metas, b), append(ats, at)
		return nil
	}

	for _, o := range outs {
		if applied[o.DeliveryID] {
			for _, e := range o.Events {
				if err := add(o.DeliveryID, e.Type, e.Provider, e.Meta, e.At); err != nil {
					return err
				}
			}
			continue
		}
		if len(o.Events) == 0 {
			meta := map[string]any{"status": string(o.Next), "attempt": o.Attempt}
			if err := add(o.DeliveryID, domain.EventStaleOutcome, o.Provider, meta, time.Time{}); err != nil {
				return err
			}
			continue
		}
		for _, e := range o.Events {
			meta := make(map[string]any, len(e.Meta)+2)
			for k, v := range e.Meta {
				meta[k] = v
			}
			meta["type"], meta["attempt"] = string(e.Type), o.Attempt
			if err := add(o.DeliveryID, domain.EventStaleOutcome, e.Provider, meta, e.At); err != nil {
				return err
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if _, err := tx.tx.Exec(ctx, insertEventsSQL, ids, types, providers, metas, ats); err != nil {
		return fmt.Errorf("insert events: %w", mapErr(err))
	}
	return nil
}
