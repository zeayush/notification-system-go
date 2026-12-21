package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/zeayush/notification-system-go/internal/domain"
)

const userColumns = `id, coalesce(name, ''), coalesce(email, ''), coalesce(phone_e164, ''),
       locale, timezone, attrs, created_at, updated_at`

func scanUser(row pgx.Row) (domain.User, error) {
	var u domain.User
	err := row.Scan(&u.ID, &u.Name, &u.Email, &u.PhoneE164, &u.Locale, &u.Timezone, &u.Attrs, &u.CreatedAt, &u.UpdatedAt)
	return u, err
}

// Partial-update semantics: an empty field keeps the stored value. The hotel
// sends name/email/phone inline on every request, and a request without a phone
// must not erase the phone. (Consequence: a field can't be cleared through
// upsert; DeleteUser removes all contact data.)
//
// Index: users_pkey (ON CONFLICT target).
const upsertUserSQL = `
INSERT INTO users AS u (id, name, email, phone_e164, locale, timezone, attrs)
VALUES ($1, NULLIF($2, ''), lower(NULLIF($3, '')), NULLIF($4, ''),
        coalesce(NULLIF($5, ''), 'en'), coalesce(NULLIF($6, ''), 'Asia/Kolkata'),
        coalesce($7::jsonb, '{}'::jsonb))
ON CONFLICT (id) DO UPDATE SET
  name       = coalesce(NULLIF($2, ''), u.name),
  email      = coalesce(lower(NULLIF($3, '')), u.email),
  phone_e164 = coalesce(NULLIF($4, ''), u.phone_e164),
  locale     = coalesce(NULLIF($5, ''), u.locale),
  timezone   = coalesce(NULLIF($6, ''), u.timezone),
  attrs      = coalesce($7::jsonb, u.attrs),
  updated_at = now()
RETURNING ` + userColumns

func upsertUser(ctx context.Context, q querier, u domain.User) (domain.User, error) {
	// nil (not an empty map) keeps the stored attrs; a typed nil map would be
	// encoded as JSON null.
	var attrs any
	if u.Attrs != nil {
		attrs = u.Attrs
	}
	got, err := scanUser(q.QueryRow(ctx, upsertUserSQL, u.ID, u.Name, u.Email, u.PhoneE164, u.Locale, u.Timezone, attrs))
	if err != nil {
		return domain.User{}, fmt.Errorf("upsert user: %w", mapErr(err))
	}
	return got, nil
}

// UpsertUser creates u or updates the fields it sets, and returns the stored user.
// Email is lower-cased here, so callers don't have to.
func (s *Store) UpsertUser(ctx context.Context, u domain.User) (domain.User, error) {
	return upsertUser(ctx, s.pool, u)
}

// UpsertUser is Store.UpsertUser inside the transaction (dispatch upserts the
// inline recipient in the same transaction as the notification).
func (t *Tx) UpsertUser(ctx context.Context, u domain.User) (domain.User, error) {
	return upsertUser(ctx, t.tx, u)
}

// Index: users_pkey.
const getUserSQL = `SELECT ` + userColumns + ` FROM users WHERE id = $1`

// GetUser returns the user, or domain.ErrNotFound.
func (s *Store) GetUser(ctx context.Context, id string) (domain.User, error) {
	u, err := scanUser(s.pool.QueryRow(ctx, getUserSQL, id))
	if err != nil {
		return domain.User{}, fmt.Errorf("get user: %w", mapErr(err))
	}
	return u, nil
}

// Index: deliveries_user (user_id, created_at DESC).
const scrubDeliveryAddressesSQL = `
UPDATE deliveries SET address = NULL, updated_at = now()
WHERE user_id = $1 AND address IS NOT NULL`

// Devices and preferences go with the user (ON DELETE CASCADE).
const deleteUserSQL = `DELETE FROM users WHERE id = $1`

// DeleteUser removes the user's contact data, devices and preferences, and
// scrubs the address snapshots in their deliveries, in one transaction (A12).
// Delivery rows stay, anonymised, as history; active ones are SKIPPED with
// no_address at claim time. A missing user is domain.ErrNotFound.
func (s *Store) DeleteUser(ctx context.Context, id string) error {
	return s.WithTx(ctx, func(tx *Tx) error {
		if _, err := tx.tx.Exec(ctx, scrubDeliveryAddressesSQL, id); err != nil {
			return fmt.Errorf("scrub delivery addresses: %w", mapErr(err))
		}
		tag, err := tx.tx.Exec(ctx, deleteUserSQL, id)
		if err != nil {
			return fmt.Errorf("delete user: %w", mapErr(err))
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("delete user: %w", domain.ErrNotFound)
		}
		return nil
	})
}
