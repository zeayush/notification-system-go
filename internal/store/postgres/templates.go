package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Index: templates_pkey (a duplicate key is a unique violation → ErrConflict).
const createTemplateSQL = `
INSERT INTO templates (key, category, default_channels) VALUES ($1, $2, $3::text[])`

// CreateTemplate creates a template with no versions. Errors: domain.ErrConflict
// if key exists, *domain.ValidationError for an unknown category.
func (s *Store) CreateTemplate(ctx context.Context, key, category string, defaults []domain.Channel) error {
	_, err := s.pool.Exec(ctx, createTemplateSQL, key, category, channelStrings(defaults))
	if fkViolation(err, "templates_category_fkey") {
		return &domain.ValidationError{Field: "category", Msg: fmt.Sprintf("unknown category %q", category)}
	}
	if err != nil {
		return fmt.Errorf("create template: %w", mapErr(err))
	}
	return nil
}

// Locks the template row, so concurrent CreateVersion calls for one key take
// turns and can't pick the same number. Index: templates_pkey.
const lockTemplateSQL = `SELECT 1 FROM templates WHERE key = $1 FOR UPDATE`

// Index: template_versions_pkey (prefix template_key).
const nextVersionSQL = `SELECT coalesce(max(version), 0) + 1 FROM template_versions WHERE template_key = $1`

const insertSourceSQL = `
INSERT INTO template_versions
  (template_key, version, channel, locale, subject, body_text, body_html, push_title, link,
   provider_params, required_vars, optional_vars)
VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6, NULLIF($7, ''), NULLIF($8, ''), NULLIF($9, ''),
        $10::jsonb, $11::text[], $12::text[])`

// CreateVersion stores srcs as key's next version and returns its number. All
// sources go in one transaction, so a version is never seen half-written (the
// renderer relies on this to cache a missing source). Their Template and
// Version fields are ignored. Errors: domain.ErrTemplateNotFound.
func (s *Store) CreateVersion(ctx context.Context, key string, srcs []domain.TemplateSource) (int, error) {
	var version int
	err := s.WithTx(ctx, func(tx *Tx) error {
		var one int
		err := tx.tx.QueryRow(ctx, lockTemplateSQL, key).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("create version: %w", domain.ErrTemplateNotFound)
		}
		if err != nil {
			return fmt.Errorf("create version: lock template: %w", mapErr(err))
		}
		if err := tx.tx.QueryRow(ctx, nextVersionSQL, key).Scan(&version); err != nil {
			return fmt.Errorf("create version: next number: %w", mapErr(err))
		}

		// One round trip for all sources. unnest can't carry provider_params
		// and the var lists (arrays of arrays), so this is a batch.
		var b pgx.Batch
		for _, src := range srcs {
			params := src.ProviderParams
			if params == nil {
				params = map[string]map[string]string{}
			}
			b.Queue(insertSourceSQL, key, version, string(src.Channel), src.Locale,
				src.Subject, src.BodyText, src.BodyHTML, src.PushTitle, src.Link,
				params, nonNil(src.RequiredVars), nonNil(src.OptionalVars))
		}
		if err := tx.tx.SendBatch(ctx, &b).Close(); err != nil {
			return fmt.Errorf("create version: insert sources: %w", mapErr(err))
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return version, nil
}

// active_version has no foreign key (it can't reference part of
// template_versions' key), so the version's existence is checked here.
// Index: templates_pkey, template_versions_pkey.
const publishSQL = `
UPDATE templates SET active_version = $2
WHERE key = $1
  AND EXISTS (SELECT 1 FROM template_versions WHERE template_key = $1 AND version = $2)`

// Publish makes version the active version of key. Errors: domain.ErrNotFound
// if the key or the version doesn't exist.
func (s *Store) Publish(ctx context.Context, key string, version int) error {
	tag, err := s.pool.Exec(ctx, publishSQL, key, version)
	if err != nil {
		return fmt.Errorf("publish: %w", mapErr(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("publish %s v%d: %w", key, version, domain.ErrNotFound)
	}
	return nil
}

// Index: templates_pkey, then template_versions_pkey for the active version.
const activeMetaSQL = `
SELECT t.default_channels, t.active_version, c.name, c.mandatory, v.channel, v.locale, v.required_vars
FROM templates t
JOIN categories c ON c.name = t.category
JOIN template_versions v ON v.template_key = t.key AND v.version = t.active_version
WHERE t.key = $1
ORDER BY v.channel, v.locale`

// ActiveMeta returns what accepting a send needs to know about key's active
// version, in one query. Errors: domain.ErrTemplateNotFound if the key is
// unknown or nothing is published (both mean: you can't send this yet).
func (s *Store) ActiveMeta(ctx context.Context, key string) (domain.TemplateMeta, error) {
	return s.meta(ctx, activeMetaSQL, key)
}

// Index: templates_pkey, then template_versions_pkey for the given version.
const versionMetaSQL = `
SELECT t.default_channels, v.version, c.name, c.mandatory, v.channel, v.locale, v.required_vars
FROM templates t
JOIN categories c ON c.name = t.category
JOIN template_versions v ON v.template_key = t.key AND v.version = $2
WHERE t.key = $1
ORDER BY v.channel, v.locale`

// VersionMeta is ActiveMeta for a pinned version, published or not: a broadcast
// keeps the version it was accepted with (PLAN §22). ActiveVersion in the result
// is that version. Errors: domain.ErrTemplateNotFound.
func (s *Store) VersionMeta(ctx context.Context, key string, version int) (domain.TemplateMeta, error) {
	return s.meta(ctx, versionMetaSQL, key, version)
}

func (s *Store) meta(ctx context.Context, sql, key string, args ...any) (domain.TemplateMeta, error) {
	rows, err := s.pool.Query(ctx, sql, append([]any{key}, args...)...)
	if err != nil {
		return domain.TemplateMeta{}, fmt.Errorf("active meta: %w", mapErr(err))
	}
	defer rows.Close()

	m := domain.TemplateMeta{Key: key, Channels: map[domain.Channel]domain.TemplateChannelMeta{}}
	for rows.Next() {
		var (
			defaults        []string
			channel, locale string
			required        []string
		)
		if err := rows.Scan(&defaults, &m.ActiveVersion, &m.Category.Name, &m.Category.Mandatory,
			&channel, &locale, &required); err != nil {
			return domain.TemplateMeta{}, fmt.Errorf("active meta: %w", mapErr(err))
		}
		m.DefaultChannels = toChannels(defaults)
		cm := m.Channels[domain.Channel(channel)]
		cm.RequiredVars = required // the same for every locale of a channel (enforced on create)
		cm.Locales = append(cm.Locales, locale)
		m.Channels[domain.Channel(channel)] = cm
	}
	if err := rows.Err(); err != nil {
		return domain.TemplateMeta{}, fmt.Errorf("active meta: %w", mapErr(err))
	}
	if len(m.Channels) == 0 {
		return domain.TemplateMeta{}, fmt.Errorf("active meta %q: %w", key, domain.ErrTemplateNotFound)
	}
	return m, nil
}

// Index: templates_pkey; template_versions_pkey (prefix template_key) for the list.
const templateInfoSQL = `
SELECT t.key, t.category, t.default_channels, coalesce(t.active_version, 0), t.created_at,
       ARRAY(SELECT DISTINCT v.version FROM template_versions v WHERE v.template_key = t.key ORDER BY v.version)
FROM templates t
WHERE t.key = $1`

// Template returns key's admin view. Errors: domain.ErrTemplateNotFound.
func (s *Store) Template(ctx context.Context, key string) (domain.TemplateInfo, error) {
	var (
		info     domain.TemplateInfo
		defaults []string
	)
	err := s.pool.QueryRow(ctx, templateInfoSQL, key).Scan(
		&info.Key, &info.Category, &defaults, &info.ActiveVersion, &info.CreatedAt, &info.Versions)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.TemplateInfo{}, fmt.Errorf("template %q: %w", key, domain.ErrTemplateNotFound)
	}
	if err != nil {
		return domain.TemplateInfo{}, fmt.Errorf("template: %w", mapErr(err))
	}
	info.DefaultChannels = toChannels(defaults)
	return info, nil
}

const sourceColumns = `template_key, version, channel, locale, coalesce(subject, ''), body_text,
       coalesce(body_html, ''), coalesce(push_title, ''), coalesce(link, ''),
       provider_params, required_vars, optional_vars`

func scanSource(row pgx.Row) (domain.TemplateSource, error) {
	var (
		src     domain.TemplateSource
		channel string
	)
	err := row.Scan(&src.Template, &src.Version, &channel, &src.Locale, &src.Subject, &src.BodyText,
		&src.BodyHTML, &src.PushTitle, &src.Link, &src.ProviderParams, &src.RequiredVars, &src.OptionalVars)
	src.Channel = domain.Channel(channel)
	return src, err
}

// Index: template_versions_pkey (prefix template_key, version).
const versionSourcesSQL = `SELECT ` + sourceColumns + `
FROM template_versions WHERE template_key = $1 AND version = $2
ORDER BY channel, locale`

// VersionSources returns every source of key's version. Errors:
// domain.ErrNotFound if the version doesn't exist.
func (s *Store) VersionSources(ctx context.Context, key string, version int) ([]domain.TemplateSource, error) {
	rows, err := s.pool.Query(ctx, versionSourcesSQL, key, version)
	if err != nil {
		return nil, fmt.Errorf("version sources: %w", mapErr(err))
	}
	defer rows.Close()
	var out []domain.TemplateSource
	for rows.Next() {
		src, err := scanSource(rows)
		if err != nil {
			return nil, fmt.Errorf("version sources: %w", mapErr(err))
		}
		out = append(out, src)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("version sources: %w", mapErr(err))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("version sources %s v%d: %w", key, version, domain.ErrNotFound)
	}
	return out, nil
}

// Index: template_versions_pkey.
const sourceSQL = `SELECT ` + sourceColumns + `
FROM template_versions
WHERE template_key = $1 AND version = $2 AND channel = $3 AND locale = $4`

// Source returns one source. Errors: domain.ErrNotFound.
func (s *Store) Source(ctx context.Context, ref domain.TemplateRef) (domain.TemplateSource, error) {
	src, err := scanSource(s.pool.QueryRow(ctx, sourceSQL, ref.Template, ref.Version, string(ref.Channel), ref.Locale))
	if err != nil {
		return domain.TemplateSource{}, fmt.Errorf("source %s: %w", ref, mapErr(err))
	}
	return src, nil
}

func channelStrings(chs []domain.Channel) []string {
	out := make([]string, len(chs))
	for i, ch := range chs {
		out[i] = string(ch)
	}
	return out
}

func toChannels(ss []string) []domain.Channel {
	out := make([]domain.Channel, len(ss))
	for i, s := range ss {
		out[i] = domain.Channel(s)
	}
	return out
}

// nonNil returns s, or an empty slice for nil: pgx encodes a nil slice as NULL,
// which a NOT NULL array column rejects.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
