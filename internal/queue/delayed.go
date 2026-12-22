package queue

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"
)

// Delay adds items to KeyDelayed, the sorted set of deliveries waiting for a
// time: retries and sends due within the schedule horizon. The member is
// "stream|id" and the score the due time in Unix milliseconds. Re-adding a
// member updates its score, so a delivery has at most one delayed entry.
//
// The mover (Day 4) moves due members onto their streams. Being early or
// late here is harmless: the claim checks next_attempt_at in Postgres (A2).
func (q *Queue) Delay(ctx context.Context, items []DelayedItem) error {
	for start := 0; start < len(items); start += writeChunk {
		chunk := items[start:min(start+writeChunk, len(items))]
		members := make([]redis.Z, len(chunk))
		for i, it := range chunk {
			members[i] = redis.Z{Score: float64(it.Due.UnixMilli()), Member: DelayedMember(it.Item)}
		}
		if err := q.rdb.ZAdd(ctx, KeyDelayed, members...).Err(); err != nil {
			return fmt.Errorf("delay: %w", err)
		}
	}
	return nil
}

// DelayedMember is the KeyDelayed member for it. The mover splits it back in
// Lua at the first "|"; stream names never contain one.
func DelayedMember(it Item) string { return it.Stream + "|" + it.DeliveryID.String() }

