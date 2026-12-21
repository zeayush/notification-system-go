// Package pgtest gives each test its own real, migrated Postgres database.
//
// One container per test package (started in TestMain via Main). Migrations run
// once, into a template database; each test then gets a fresh copy with
// CREATE DATABASE … TEMPLATE (≈20 ms), so tests are isolated, can run in
// parallel and never truncate each other's tables.
//
// The package-level state below is test infrastructure owned by TestMain; it is
// the one exception to "no package-level mutable state".
package pgtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/zeayush/notification-system-go/migrations"
)

// Image is the Postgres image tests run against; it matches deploy/docker-compose.yml.
const Image = "postgres:17"

const templateDB = "tmpl"

var (
	baseURL *url.URL      // container URL; Path is replaced per database
	admin   *pgxpool.Pool // connected to the "postgres" maintenance database
	// createMu serialises CREATE DATABASE … TEMPLATE: concurrent copies of one
	// template can fail with "source database is being accessed by other users".
	createMu sync.Mutex
)

// Main starts the container, migrates the template database, runs the tests and
// removes the container. Call it from TestMain. Under -short it starts nothing:
// integration tests skip themselves through Integration.
func Main(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	flag.Parse()
	if testing.Short() {
		return m.Run()
	}
	ctx := context.Background()

	c, err := tcpostgres.Run(ctx, Image,
		tcpostgres.WithDatabase(templateDB),
		tcpostgres.WithUsername("test"),
		tcpostgres.WithPassword("test"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: start postgres: %v\n", err)
		return 1
	}
	defer func() {
		if err := testcontainers.TerminateContainer(c); err != nil {
			fmt.Fprintf(os.Stderr, "pgtest: terminate postgres: %v\n", err)
		}
	}()

	raw, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: connection string: %v\n", err)
		return 1
	}
	if baseURL, err = url.Parse(raw); err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: parse connection string: %v\n", err)
		return 1
	}
	if err := migrateTemplate(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: %v\n", err)
		return 1
	}
	if admin, err = pgxpool.New(ctx, dbURL("postgres")); err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: connect admin: %v\n", err)
		return 1
	}
	defer admin.Close()

	return m.Run()
}

// migrateTemplate applies the migrations to the template database, then closes
// every connection to it: CREATE DATABASE … TEMPLATE refuses a template with
// open connections.
func migrateTemplate(ctx context.Context) error {
	pool, err := pgxpool.New(ctx, dbURL(templateDB))
	if err != nil {
		return fmt.Errorf("connect template: %w", err)
	}
	defer pool.Close()
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	if _, err := migrations.Up(ctx, db); err != nil {
		return fmt.Errorf("migrate template: %w", err)
	}
	return nil
}

func dbURL(name string) string {
	u := *baseURL
	u.Path = "/" + name
	return u.String()
}

// Integration skips t under -short.
func Integration(t testing.TB) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: skipped under -short")
	}
}

// New returns a pool on a fresh database cloned from the migrated template. The
// database is dropped when the test ends. It skips t under -short.
func New(t testing.TB) *pgxpool.Pool {
	t.Helper()
	Integration(t)
	if admin == nil {
		t.Fatal("pgtest: call pgtest.Main from TestMain")
	}
	ctx := context.Background()
	name := "t_" + randomHex(8)
	ident := pgx.Identifier{name}.Sanitize()

	createMu.Lock()
	_, err := admin.Exec(ctx, "CREATE DATABASE "+ident+" TEMPLATE "+templateDB)
	createMu.Unlock()
	if err != nil {
		t.Fatalf("pgtest: create database: %v", err)
	}

	cfg, err := pgxpool.ParseConfig(dbURL(name))
	if err != nil {
		t.Fatalf("pgtest: parse url: %v", err)
	}
	cfg.MaxConns = 4 // many parallel tests share one server's max_connections
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pgtest: connect: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(dropCtx, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)"); err != nil {
			t.Errorf("pgtest: drop database: %v", err)
		}
	})
	return pool
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read never fails (Go 1.24+)
	return hex.EncodeToString(b)
}
