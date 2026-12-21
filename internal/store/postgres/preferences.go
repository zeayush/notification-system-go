package postgres

import (
	"context"
	"fmt"
	"slices"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Effective values: the user's override, else the category default; a mandatory
// category is always enabled. Zero rows means the user doesn't exist (the
// reference data always has rows).
// Index: user_preferences_pkey for the join; category tables are tiny.
const getPreferencesSQL = `
SELECT d.category, c.mandatory, d.channel, c.mandatory OR coalesce(p.enabled, d.enabled)
FROM category_defaults d
JOIN categories c ON c.name = d.category
LEFT JOIN user_preferences p
       ON p.user_id = $1 AND p.category = d.category AND p.channel = d.channel
WHERE EXISTS (SELECT 1 FROM users WHERE id = $1)
ORDER BY d.category, d.channel`

// GetPreferences returns the user's effective preferences, or domain.ErrNotFound.
func (s *Store) GetPreferences(ctx context.Context, userID string) (domain.EffectivePreferences, error) {
	rows, err := s.pool.Query(ctx, getPreferencesSQL, userID)
	if err != nil {
		return domain.EffectivePreferences{}, fmt.Errorf("get preferences: %w", mapErr(err))
	}
	defer rows.Close()

	out := domain.EffectivePreferences{Values: domain.Preferences{}}
	for rows.Next() {
		var (
			category, channel  string
			mandatory, enabled bool
		)
		if err := rows.Scan(&category, &mandatory, &channel, &enabled); err != nil {
			return domain.EffectivePreferences{}, fmt.Errorf("get preferences: %w", mapErr(err))
		}
		if out.Values[category] == nil {
			out.Values[category] = map[domain.Channel]bool{}
			if mandatory {
				out.Mandatory = append(out.Mandatory, category)
			}
		}
		out.Values[category][domain.Channel(channel)] = enabled
	}
	if err := rows.Err(); err != nil {
		return domain.EffectivePreferences{}, fmt.Errorf("get preferences: %w", mapErr(err))
	}
	if len(out.Values) == 0 {
		return domain.EffectivePreferences{}, fmt.Errorf("get preferences: user: %w", domain.ErrNotFound)
	}
	return out, nil
}

// Index: categories_pkey.
const categoriesByNameSQL = `SELECT name, mandatory FROM categories WHERE name = ANY ($1)`

// One round trip for the whole update.
// Index: user_preferences_pkey (ON CONFLICT target).
const setPreferencesSQL = `
INSERT INTO user_preferences (user_id, category, channel, enabled)
SELECT $1, u.category, u.channel, u.enabled
FROM unnest($2::text[], $3::text[], $4::bool[]) AS u(category, channel, enabled)
ON CONFLICT (user_id, category, channel) DO UPDATE SET
  enabled    = EXCLUDED.enabled,
  updated_at = now()`

// Index: users_pkey.
const userExistsSQL = `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1)`

// SetPreferences stores overrides for the user. Changing a mandatory category,
// or naming an unknown one, is a *domain.ValidationError: rejected, never
// silently ignored. An unknown user is domain.ErrNotFound. Channels must be
// deliverable; the caller validates them.
func (s *Store) SetPreferences(ctx context.Context, userID string, p domain.Preferences) error {
	names := make([]string, 0, len(p))
	for category := range p {
		names = append(names, category)
	}
	slices.Sort(names) // deterministic errors and insert order

	return s.WithTx(ctx, func(tx *Tx) error {
		if err := checkCategories(ctx, tx, names); err != nil {
			return err
		}
		var cats, chans []string
		var enabled []bool
		for _, category := range names {
			channels := make([]domain.Channel, 0, len(p[category]))
			for ch := range p[category] {
				channels = append(channels, ch)
			}
			slices.Sort(channels)
			for _, ch := range channels {
				cats = append(cats, category)
				chans = append(chans, string(ch))
				enabled = append(enabled, p[category][ch])
			}
		}

		if len(cats) == 0 { // nothing to write, but a missing user is still an error
			var exists bool
			if err := tx.tx.QueryRow(ctx, userExistsSQL, userID).Scan(&exists); err != nil {
				return fmt.Errorf("set preferences: %w", mapErr(err))
			}
			if !exists {
				return fmt.Errorf("set preferences: user: %w", domain.ErrNotFound)
			}
			return nil
		}
		// A missing user fails the user_id foreign key → domain.ErrNotFound.
		if _, err := tx.tx.Exec(ctx, setPreferencesSQL, userID, cats, chans, enabled); err != nil {
			return fmt.Errorf("set preferences: %w", mapErr(err))
		}
		return nil
	})
}

// checkCategories rejects unknown and mandatory categories, so the caller gets a
// 400 naming the category rather than a foreign-key 404.
func checkCategories(ctx context.Context, tx *Tx, names []string) error {
	if len(names) == 0 {
		return nil
	}
	rows, err := tx.tx.Query(ctx, categoriesByNameSQL, names)
	if err != nil {
		return fmt.Errorf("load categories: %w", mapErr(err))
	}
	defer rows.Close()
	mandatory := map[string]bool{}
	for rows.Next() {
		var name string
		var m bool
		if err := rows.Scan(&name, &m); err != nil {
			return fmt.Errorf("load categories: %w", mapErr(err))
		}
		mandatory[name] = m
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load categories: %w", mapErr(err))
	}
	for _, name := range names {
		m, known := mandatory[name]
		switch {
		case !known:
			return &domain.ValidationError{Field: name, Msg: "unknown category"}
		case m:
			return &domain.ValidationError{Field: name, Msg: "mandatory category cannot be changed"}
		}
	}
	return nil
}
