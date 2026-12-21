package postgres_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/store/postgres"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
	"github.com/zeayush/notification-system-go/migrations"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// newStore returns a Store on a fresh database, plus the raw pool for assertions.
func newStore(t *testing.T) (*postgres.Store, *pgxpool.Pool) {
	t.Helper()
	db := pgtest.New(t)
	return postgres.New(db, &ids.Seq{}), db
}

// TestRankMatchesSQL keeps domain.Status.Rank and SQL delivery_rank() in step.
func TestRankMatchesSQL(t *testing.T) {
	t.Parallel()
	_, db := newStore(t)
	for _, s := range domain.Statuses() {
		var got int
		if err := db.QueryRow(t.Context(), `SELECT delivery_rank($1)`, string(s)).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != s.Rank() {
			t.Errorf("delivery_rank(%s) = %d; Go Rank() = %d", s, got, s.Rank())
		}
	}
}

// TestStatusCheckMatchesDomain proves the deliveries.status CHECK accepts every
// Go status (and so was updated when one was added).
func TestStatusCheckMatchesDomain(t *testing.T) {
	t.Parallel()
	_, db := newStore(t)
	for _, s := range domain.Statuses() {
		pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{Status: string(s)})
	}
}

// TestMigrationsUpDownUp catches a broken Down section before anyone needs it.
func TestMigrationsUpDownUp(t *testing.T) {
	t.Parallel()
	pool := pgtest.New(t)
	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()

	if err := migrations.DownTo(ctx, db, 0); err != nil {
		t.Fatalf("down: %v", err)
	}
	var tables int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'goose_db_version'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatalf("%d tables left after migrating down to 0", tables)
	}
	v, err := migrations.Up(ctx, db)
	if err != nil {
		t.Fatalf("up again: %v", err)
	}
	if v < 2 {
		t.Fatalf("version after up = %d", v)
	}
}

func TestWithTx_RollsBackAndPassesDomainErrorsThrough(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	sentinel := &domain.ValidationError{Field: "x", Msg: "boom"}

	err := st.WithTx(t.Context(), func(tx *postgres.Tx) error {
		if _, err := tx.UpsertUser(t.Context(), domain.User{ID: "rolled_back"}); err != nil {
			return err
		}
		return sentinel
	})
	var ve *domain.ValidationError
	if !errors.As(err, &ve) || ve != sentinel {
		t.Fatalf("WithTx err = %v; want the sentinel", err)
	}
	var n int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM users WHERE id = 'rolled_back'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("the transaction was not rolled back")
	}
}

func TestPing(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	if err := st.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
}
