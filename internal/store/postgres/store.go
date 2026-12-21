// Package postgres holds every SQL statement in the system.
//
// Each statement is a const next to the one method that runs it, with a comment
// naming the index it relies on. Services never import this package: they
// declare the small interfaces they need in their own ports.go, and cmd/*
// passes *Store in. Driver errors are translated into domain errors in one place
// (errors.go); nothing outside this package sees pgx or pgconn errors.
package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zeayush/notification-system-go/internal/platform/ids"
)

// Store runs queries against the pool.
type Store struct {
	pool *pgxpool.Pool
	ids  ids.Gen
}

// New returns a Store. It panics on nil dependencies: that is a wiring bug.
func New(pool *pgxpool.Pool, gen ids.Gen) *Store {
	if pool == nil || gen == nil {
		panic("postgres.New: nil pool or id generator")
	}
	return &Store{pool: pool, ids: gen}
}

// querier is satisfied by *pgxpool.Pool, *pgxpool.Conn and pgx.Tx, so each query
// is written once, as an unexported function taking a querier, and works both
// inside and outside a transaction.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Tx exposes the store methods that must run inside a caller-controlled
// transaction. Services see it only through their own port interfaces.
type Tx struct {
	s  *Store
	tx pgx.Tx
}

// WithTx runs fn in a transaction, committing if fn returns nil and rolling back
// otherwise. Domain errors from fn pass through untouched; driver errors from
// begin or commit are translated.
func (s *Store) WithTx(ctx context.Context, fn func(*Tx) error) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return fn(&Tx{s: s, tx: tx})
	})
	if err != nil {
		return fmt.Errorf("transaction: %w", mapErr(err))
	}
	return nil
}

// Ping checks that Postgres answers.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping: %w", mapErr(err))
	}
	return nil
}
