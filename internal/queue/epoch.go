package queue

import (
	"context"
	"errors"
	"fmt"

	"github.com/redis/go-redis/v9"
)

// Epoch returns the current epoch. ok is false if there is none: Redis is new,
// or lost its data, and the sweeper must rebuild the queues from Postgres (A3).
func (q *Queue) Epoch(ctx context.Context) (epoch string, ok bool, err error) {
	v, err := q.rdb.Get(ctx, KeyEpoch).Result()
	switch {
	case errors.Is(err, redis.Nil):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("read epoch: %w", err)
	}
	return v, true, nil
}

// InitEpoch stores candidate as the epoch unless one exists, and returns the
// epoch now stored: candidate, or the one another sweeper stored first.
//
// Only the sweeper calls it, and only after a rebuild has finished. Setting it
// first and then crashing mid-rebuild would leave a valid-looking epoch over
// half-rebuilt queues, and no sweeper would rebuild again.
func (q *Queue) InitEpoch(ctx context.Context, candidate string) (string, error) {
	// SET NX GET (Redis 7): one atomic command that sets if absent and returns
	// the previous value, so two sweepers agree on one epoch.
	prev, err := q.rdb.SetArgs(ctx, KeyEpoch, candidate, redis.SetArgs{Mode: "NX", Get: true}).Result()
	switch {
	case errors.Is(err, redis.Nil):
		return candidate, nil // nothing was there: ours is stored
	case err != nil:
		return "", fmt.Errorf("init epoch: %w", err)
	}
	return prev, nil
}
