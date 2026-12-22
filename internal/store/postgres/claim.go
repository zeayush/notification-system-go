package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Claim and load in one statement (PLAN §10, §24.10, with A1, A2, A11).
//
// The data-modifying CTE runs exactly once, and the outer SELECT reads its
// RETURNING rows, not the table, so "claim" and "load" can't disagree.
//
// Two workers claiming the same IDs: the second UPDATE blocks on the first's
// row locks, then, under READ COMMITTED, re-evaluates its WHERE against the
// committed row (SENDING, live lease) and skips it. That re-check is the whole
// basis of "only one worker sends a delivery".
//
// Durations travel as float seconds ($2, $3), so no interval encoding is
// involved. now() is the database's clock: every comparison happens here
// (A11), and $3, the skew, lets a row due a moment from now be taken instead
// of acked and lost.
//
// Index: deliveries_pkey for ANY($1); the joins are by primary key, except
// devices (devices_active_by_user).
const claimSQL = `
WITH claimed AS (
  UPDATE deliveries d
     SET status = 'SENDING', attempts = d.attempts + 1,
         locked_until = now() + $2::float8 * interval '1 second', updated_at = now()
   WHERE d.id = ANY($1::uuid[])
     AND (   (d.status IN ('PENDING','RETRY') AND d.next_attempt_at <= now() + $3::float8 * interval '1 second')
          OR (d.status = 'SENDING' AND d.locked_until < now()))
  RETURNING d.id, d.notification_id, d.user_id, d.channel, d.priority, d.address, d.attempts,
            d.max_attempts, d.next_attempt_at, d.locked_until, d.created_at
)
SELECT c.id, c.notification_id, c.user_id, c.channel, c.priority, coalesce(c.address, ''),
       c.attempts, c.max_attempts, c.next_attempt_at, c.locked_until, c.created_at,
       n.template_key, n.template_version, n.category, cat.mandatory, n.data, n.expires_at,
       u.id IS NOT NULL, coalesce(u.name, ''), coalesce(u.locale, ''), coalesce(u.timezone, ''),
       cat.mandatory OR coalesce(up.enabled, cd.enabled, false),
       s.address IS NOT NULL,
       coalesce(dev.devices, '[]'::json)
  FROM claimed c
  JOIN notifications n ON n.id = c.notification_id
  JOIN categories cat  ON cat.name = n.category
  LEFT JOIN users u    ON u.id = c.user_id
  LEFT JOIN user_preferences up
         ON up.user_id = c.user_id AND up.category = n.category AND up.channel = c.channel
  LEFT JOIN category_defaults cd
         ON cd.category = n.category AND cd.channel = c.channel
  LEFT JOIN suppressions s
         ON s.channel = c.channel AND s.address = c.address
  LEFT JOIN LATERAL (
         SELECT json_agg(json_build_object('id', dv.id, 'platform', dv.platform, 'token', dv.token)
                         ORDER BY dv.created_at) AS devices
           FROM devices dv
          WHERE c.channel = 'push' AND dv.user_id = c.user_id AND dv.disabled_at IS NULL
       ) dev ON true`

type deviceJSON struct {
	ID       uuid.UUID `json:"id"`
	Platform string    `json:"platform"`
	Token    string    `json:"token"`
}

// ClaimBatch moves the due rows among ids to SENDING with a lease and returns
// them with everything a send needs. IDs that aren't claimable (not due,
// leased by another worker, already settled, missing) are simply absent: the
// caller acks their stream entries. The returned Attempts is the value after
// this claim's increment, the fencing token for the outcome (A1).
func (s *Store) ClaimBatch(ctx context.Context, ids []uuid.UUID, lease, skew time.Duration) ([]domain.ClaimedDelivery, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, claimSQL, ids, lease.Seconds(), skew.Seconds())
	if err != nil {
		return nil, fmt.Errorf("claim: %w", mapErr(err))
	}
	defer rows.Close()

	out := make([]domain.ClaimedDelivery, 0, len(ids))
	for rows.Next() {
		var (
			d                      domain.ClaimedDelivery
			channel, priority      string
			data                   []byte
			userExists             bool
			name, locale, timezone string
			devices                []deviceJSON
		)
		if err := rows.Scan(&d.ID, &d.NotificationID, &d.UserID, &channel, &priority, &d.Address,
			&d.Attempts, &d.MaxAttempts, &d.NextAttemptAt, &d.LockedUntil, &d.CreatedAt,
			&d.TemplateKey, &d.TemplateVersion, &d.Category, &d.Mandatory, &data, &d.ExpiresAt,
			&userExists, &name, &locale, &timezone, &d.Allowed, &d.Suppressed, &devices); err != nil {
			return nil, fmt.Errorf("claim: %w", mapErr(err))
		}
		d.Channel = domain.Channel(channel)
		d.Priority = domain.Priority(priority)
		d.Status = domain.StatusSending
		if d.Data, err = decodeData(data); err != nil {
			return nil, fmt.Errorf("claim %s: %w", d.ID, err)
		}
		if userExists {
			d.User = &domain.User{ID: d.UserID, Name: name, Locale: locale, Timezone: timezone}
		}
		for _, dv := range devices {
			d.Devices = append(d.Devices, domain.Device{
				ID: dv.ID, UserID: d.UserID, Platform: domain.Platform(dv.Platform), Token: dv.Token,
			})
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim: %w", mapErr(err))
	}
	return out, nil
}

// decodeData decodes notifications.data with UseNumber: amounts must reach
// the template as the digits the client sent, not as a float64.
func decodeData(b []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("decode data: %w", err)
	}
	return m, nil
}
