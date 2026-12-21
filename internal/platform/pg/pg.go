// Package pg opens the Postgres connection pool with per-role safety settings.
package pg

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Config is what Open needs. Build it with config.PGConfig.Pool.
type Config struct {
	URL      string
	MaxConns int32
	// StatementTimeout is the server-side limit per statement: the last line of
	// defence against a runaway query holding locks. API 5s; worker 60s (the
	// fan-out planner scans the users index). Zero means no limit (migrations).
	StatementTimeout time.Duration
	// AppName shows in pg_stat_activity ("notify-api", "notify-worker").
	AppName string
}

// pingTimeout bounds the start-up connectivity check. Compose's depends_on
// handles start order, so Open fails fast instead of retrying for ever.
const pingTimeout = 5 * time.Second

// Open parses c, applies the runtime parameters, connects and pings.
func Open(ctx context.Context, c Config) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(c.URL)
	if err != nil {
		// pgx redacts the password from parse errors.
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	if c.MaxConns > 0 {
		cfg.MaxConns = c.MaxConns
	}
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.HealthCheckPeriod = 30 * time.Second

	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	if c.AppName != "" {
		cfg.ConnConfig.RuntimeParams["application_name"] = c.AppName
	}
	if c.StatementTimeout > 0 {
		cfg.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(c.StatementTimeout.Milliseconds(), 10)
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return pool, nil
}
