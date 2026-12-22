package queue

import (
	"context"
	_ "embed"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

//go:embed mover.lua
var moverSrc string

// moverScript is loaded once; Run uses EVALSHA and falls back to EVAL on
// NOSCRIPT, which matters after a wipe, because the script cache goes too.
var moverScript = redis.NewScript(moverSrc)

// moverMaxBatches caps one MoveAllDue call, so a large backlog of due items
// can't keep one caller (and Redis, a batch at a time) busy indefinitely.
const moverMaxBatches = 20

// Delay adds items to KeyDelayed, the sorted set of deliveries waiting for a
// time: retries and sends due within the schedule horizon. The member is
// "stream|id" and the score the due time in Unix milliseconds. Re-adding a
// member updates its score, so a delivery has at most one delayed entry.
//
// The mover (MoveDue) moves due members onto their streams. Being early or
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

// MoveDue moves up to batch members due at now onto their streams and returns
// how many it removed. It runs at app time while the claim checks database
// time; CLAIM_SKEW absorbs the difference (A11).
func (q *Queue) MoveDue(ctx context.Context, now time.Time, batch int) (int, error) {
	n, err := moverScript.Run(ctx, q.rdb, []string{KeyDelayed}, now.UnixMilli(), batch).Int()
	if err != nil {
		return 0, fmt.Errorf("move due: %w", err)
	}
	return n, nil
}

// MoveAllDue calls MoveDue until a batch comes back short, at most
// moverMaxBatches times. It is the body of the mover loop (cmd/worker runs it
// every 250 ms with run.Every): a full batch means more may be due, so it
// continues immediately instead of waiting for the next tick.
func (q *Queue) MoveAllDue(ctx context.Context, now func() time.Time, batch int) error {
	for range moverMaxBatches {
		n, err := q.MoveDue(ctx, now(), batch)
		if err != nil {
			return err
		}
		if n < batch {
			return nil
		}
	}
	return nil
}
