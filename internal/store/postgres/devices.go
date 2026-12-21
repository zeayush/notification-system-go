package postgres

import (
	"context"
	"fmt"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Re-registering a token moves it to the new user and re-enables it (PLAN §22:
// the same FCM token registered by a different user moves).
// Index: devices_token_key (ON CONFLICT target).
const registerDeviceSQL = `
INSERT INTO devices (id, user_id, platform, token)
VALUES ($1, $2, $3, $4)
ON CONFLICT (token) DO UPDATE SET
  user_id         = EXCLUDED.user_id,
  platform        = EXCLUDED.platform,
  last_seen_at    = now(),
  disabled_at     = NULL,
  disabled_reason = NULL
RETURNING id, user_id, platform, token`

// RegisterDevice stores d for its user and returns the stored device (its ID is
// the existing one if the token was already known). An unknown user is
// domain.ErrNotFound.
func (s *Store) RegisterDevice(ctx context.Context, d domain.Device) (domain.Device, error) {
	var out domain.Device
	err := s.pool.QueryRow(ctx, registerDeviceSQL, s.ids.New(), d.UserID, string(d.Platform), d.Token).
		Scan(&out.ID, &out.UserID, &out.Platform, &out.Token)
	if err != nil {
		return domain.Device{}, fmt.Errorf("register device: %w", mapErr(err))
	}
	return out, nil
}

// A soft delete, so a late FCM UNREGISTERED for this token still matches a row.
// Idempotent: removing a removed device keeps its first removal time and reason.
// Index: devices_token_key.
const removeDeviceSQL = `
UPDATE devices SET
  disabled_at     = coalesce(disabled_at, now()),
  disabled_reason = coalesce(disabled_reason, 'user_removed')
WHERE token = $2 AND user_id = $1`

// RemoveDevice disables the user's device with this token. A token the user
// doesn't own is domain.ErrNotFound.
func (s *Store) RemoveDevice(ctx context.Context, userID, token string) error {
	tag, err := s.pool.Exec(ctx, removeDeviceSQL, userID, token)
	if err != nil {
		return fmt.Errorf("remove device: %w", mapErr(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("remove device: %w", domain.ErrNotFound)
	}
	return nil
}
