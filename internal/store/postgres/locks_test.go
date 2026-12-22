package postgres_test

import (
	"testing"

	"github.com/zeayush/notification-system-go/internal/store/postgres"
)

func TestTryAdvisoryLock(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()

	unlock, ok, err := st.TryAdvisoryLock(ctx, postgres.LockSweeper)
	if err != nil || !ok {
		t.Fatalf("first lock: ok %v, %v", ok, err)
	}

	// A second holder (another pooled connection, as another process would be) is refused.
	if _, ok, err := st.TryAdvisoryLock(ctx, postgres.LockSweeper); err != nil || ok {
		t.Fatalf("second lock: ok %v, %v; want refused", ok, err)
	}
	// Other keys are independent.
	other, ok, err := st.TryAdvisoryLock(ctx, postgres.LockRetention)
	if err != nil || !ok {
		t.Fatalf("other key: ok %v, %v", ok, err)
	}
	other()

	// A9: the unlock ran on the holding connection, so the lock is really free,
	// and no pooled connection is left holding it.
	unlock()
	var held int
	// pg_locks is server-wide and tests share the server: count this database only.
	if err := db.QueryRow(ctx, `
		SELECT count(*) FROM pg_locks
		 WHERE locktype = 'advisory' AND granted
		   AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != 0 {
		t.Fatalf("%d advisory locks still held after unlock", held)
	}
	again, ok, err := st.TryAdvisoryLock(ctx, postgres.LockSweeper)
	if err != nil || !ok {
		t.Fatalf("relock: ok %v, %v", ok, err)
	}
	again()
}

func TestLockKeysAreDistinct(t *testing.T) {
	t.Parallel()
	keys := map[int64]bool{postgres.LockSweeper: true, postgres.LockRetention: true, postgres.LockCompletion: true}
	if len(keys) != 3 {
		t.Fatal("two advisory lock names hash to the same key")
	}
}
