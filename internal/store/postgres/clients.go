package postgres

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/zeayush/notification-system-go/internal/domain"
)

const clientColumns = `id, name, scopes, disabled_at IS NOT NULL`

func scanClient(row pgx.Row) (domain.Client, error) {
	var (
		c      domain.Client
		scopes []string
	)
	if err := row.Scan(&c.ID, &c.Name, &scopes, &c.Disabled); err != nil {
		return domain.Client{}, err
	}
	c.Scopes = make([]domain.Scope, len(scopes))
	for i, s := range scopes {
		c.Scopes[i] = domain.Scope(s)
	}
	return c, nil
}

// The CHECK on api_clients.scopes rejects unknown scopes.
const createClientSQL = `
INSERT INTO api_clients (id, name, key_hash, scopes)
VALUES ($1, $2, $3, $4)
RETURNING ` + clientColumns

// CreateClient stores a client with the hash of its API key. A duplicate name or
// key hash is domain.ErrConflict.
func (s *Store) CreateClient(ctx context.Context, name string, scopes []domain.Scope, keyHash [32]byte) (domain.Client, error) {
	raw := make([]string, len(scopes))
	for i, sc := range scopes {
		raw[i] = string(sc)
	}
	c, err := scanClient(s.pool.QueryRow(ctx, createClientSQL, s.ids.New(), name, keyHash[:], raw))
	if err != nil {
		return domain.Client{}, fmt.Errorf("create client %q: %w", name, mapErr(err))
	}
	return c, nil
}

// Index: api_clients_key_hash_key (UNIQUE).
const clientByKeyHashSQL = `SELECT ` + clientColumns + ` FROM api_clients WHERE key_hash = $1`

// ClientByKeyHash returns the client owning the key with this hash, disabled or
// not (the caller decides). An unknown hash is domain.ErrNotFound.
func (s *Store) ClientByKeyHash(ctx context.Context, keyHash [32]byte) (domain.Client, error) {
	c, err := scanClient(s.pool.QueryRow(ctx, clientByKeyHashSQL, keyHash[:]))
	if err != nil {
		return domain.Client{}, fmt.Errorf("client by key hash: %w", mapErr(err))
	}
	return c, nil
}

// Sequential scan: api_clients holds a handful of rows.
const hasAdminClientSQL = `
SELECT EXISTS (SELECT 1 FROM api_clients WHERE 'admin' = ANY (scopes) AND disabled_at IS NULL)`

// HasAdminClient reports whether an enabled client has the admin scope.
func (s *Store) HasAdminClient(ctx context.Context) (bool, error) {
	var ok bool
	if err := s.pool.QueryRow(ctx, hasAdminClientSQL).Scan(&ok); err != nil {
		return false, fmt.Errorf("has admin client: %w", mapErr(err))
	}
	return ok, nil
}

// Index: api_clients_pkey.
const disableClientSQL = `
UPDATE api_clients SET disabled_at = coalesce(disabled_at, now()) WHERE id = $1`

// DisableClient revokes a client's key. Caches in running API processes honour
// it within their TTL (60 s). An unknown ID is domain.ErrNotFound.
func (s *Store) DisableClient(ctx context.Context, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, disableClientSQL, id)
	if err != nil {
		return fmt.Errorf("disable client: %w", mapErr(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("disable client: %w", domain.ErrNotFound)
	}
	return nil
}
