package postgres

import (
	"context"
	"fmt"
	"hash/fnv"
	"time"
)

// Advisory lock keys. Each is derived from a name, once, here, so no two
// loops can pick the same number by accident.
var (
	LockSweeper    = lockKey("notify:sweeper")
	LockRetention  = lockKey("notify:retention")
	LockCompletion = lockKey("notify:completion")
)

func lockKey(name string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(name)) // hash.Hash.Write never fails
	return int64(h.Sum64())      //nolint:gosec // a bit pattern, not a quantity: wrapping is intended
}

// unlockTimeout bounds the unlock at release time, which runs on a fresh
// context because the caller's is often already cancelled (shutdown).
const unlockTimeout = 5 * time.Second

// TryAdvisoryLock takes the session-level advisory lock key without waiting.
// If another session holds it, ok is false and nothing is held.
//
// A9: session locks belong to a connection, so the lock is taken on a
// connection acquired for the purpose and held until unlock, which unlocks on
// that same connection and releases it. Taking it through the pool would let
// the unlock run on a different connection, fail silently, and leave the lock
// held by an idle pooled connection. A holder that crashes loses its
// connection, and the lock with it, which is exactly the property wanted.
//
// (pg_try_advisory_xact_lock would also be safe, but it would hold a
// transaction open across a whole sweeper pass, Redis calls included.)
func (s *Store) TryAdvisoryLock(ctx context.Context, key int64) (unlock func(), ok bool, err error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("advisory lock: acquire: %w", mapErr(err))
	}
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&ok); err != nil {
		conn.Release()
		return nil, false, fmt.Errorf("advisory lock: %w", mapErr(err))
	}
	if !ok {
		conn.Release()
		return nil, false, nil
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTimeout)
		defer cancel()
		var released bool
		if err := conn.QueryRow(ctx, `SELECT pg_advisory_unlock($1)`, key).Scan(&released); err != nil || !released {
			// The session's state is unknown: destroy the connection instead
			// of returning it to the pool still holding the lock.
			_ = conn.Conn().Close(ctx)
		}
		conn.Release()
	}, true, nil
}
