package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// EnsureGroups creates the consumer groups: GroupWorkers on every delivery
// stream and GroupFanout on StreamFanout. A group that exists is left alone.
//
// Groups start at ID 0, not $ (A5). With $, a group created after a wipe would
// skip every entry the API or the sweeper added in the meantime, and those
// deliveries would sit unread until the sweeper re-added them.
func (q *Queue) EnsureGroups(ctx context.Context) error {
	for _, s := range DeliveryStreams() {
		if err := q.createGroup(ctx, s, GroupWorkers); err != nil {
			return err
		}
	}
	return q.createGroup(ctx, StreamFanout, GroupFanout)
}

func (q *Queue) createGroup(ctx context.Context, stream, group string) error {
	err := q.rdb.XGroupCreateMkStream(ctx, stream, group, "0").Err()
	if err != nil && !strings.HasPrefix(err.Error(), "BUSYGROUP") {
		return fmt.Errorf("create group %s on %s: %w", group, stream, err)
	}
	return nil
}

// Enqueue adds items to their streams, pipelined writeChunk at a time. On an
// error some items may have been added; that's harmless, because the sweeper
// re-adds whatever isn't marked enqueued and a duplicate entry costs one claim
// that finds nothing to do.
func (q *Queue) Enqueue(ctx context.Context, items []Item) error {
	for start := 0; start < len(items); start += writeChunk {
		chunk := items[start:min(start+writeChunk, len(items))]
		_, err := q.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
			for _, it := range chunk {
				p.XAdd(ctx, &redis.XAddArgs{Stream: it.Stream, Values: []any{fieldDelivery, it.DeliveryID.String()}})
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("enqueue: %w", err)
		}
	}
	return nil
}

// Read returns up to n entries never delivered to any consumer of group (XREADGROUP
// with ">"), blocking up to block (which must be positive, and shorter than the
// client's read timeout: see redisx.XReadBlock). A timeout returns no entries
// and no error.
//
// If the group is missing (Redis was wiped or restarted empty) it is recreated
// at 0 and the read retried once (A5). Entries whose delivery ID is missing or
// malformed are poison: they are logged, acked and deleted, never returned.
func (q *Queue) Read(ctx context.Context, stream, group, consumer string, n int, block time.Duration) ([]Msg, error) {
	entries, err := q.read(ctx, stream, group, consumer, n, block)
	if err != nil {
		return nil, err
	}
	return q.parse(ctx, stream, group, entries)
}

func (q *Queue) read(ctx context.Context, stream, group, consumer string, n int, block time.Duration) ([]redis.XMessage, error) {
	args := &redis.XReadGroupArgs{
		Group: group, Consumer: consumer, Streams: []string{stream, ">"}, Count: int64(n), Block: block,
	}
	res, err := q.rdb.XReadGroup(ctx, args).Result()
	if err != nil && strings.HasPrefix(err.Error(), "NOGROUP") {
		q.log.WarnContext(ctx, "consumer group missing; recreating at 0", slog.String("stream", stream), slog.String("group", group))
		if err := q.createGroup(ctx, stream, group); err != nil {
			return nil, err
		}
		res, err = q.rdb.XReadGroup(ctx, args).Result()
	}
	switch {
	case errors.Is(err, redis.Nil):
		return nil, nil // the block timed out with nothing to read
	case err != nil:
		return nil, fmt.Errorf("read %s: %w", stream, err)
	}
	var entries []redis.XMessage
	for _, s := range res {
		entries = append(entries, s.Messages...)
	}
	return entries, nil
}

// AckDel acknowledges and deletes entries in one round trip. Deleting keeps
// XLEN equal to the real backlog, which is what the depth metric and the
// fan-out back-pressure (Day 9) read.
func (q *Queue) AckDel(ctx context.Context, stream, group string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := q.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		p.XAck(ctx, stream, group, ids...)
		p.XDel(ctx, stream, ids...)
		return nil
	})
	if err != nil {
		return fmt.Errorf("ack %d entries on %s: %w", len(ids), stream, err)
	}
	return nil
}

// reclaimScans bounds how many XAUTOCLAIM calls one Reclaim makes. Each call
// scans at most ten times its COUNT entries of the pending list, so a long
// list of entries that aren't idle yet can't keep Reclaim looping.
const reclaimScans = 10

// Reclaim takes over up to n entries that were delivered to some consumer of
// group but not acked within minIdle: the consumer died or is stuck. XREADGROUP
// with ">" never returns those again; this is the only way back to them.
//
// Since Redis 7, XAUTOCLAIM itself drops entries that were deleted while
// pending from the pending list, so they need no ack here.
func (q *Queue) Reclaim(ctx context.Context, stream, group, consumer string, minIdle time.Duration, n int) ([]Msg, error) {
	entries, err := q.reclaim(ctx, stream, group, consumer, minIdle, n)
	if err != nil {
		return nil, err
	}
	return q.parse(ctx, stream, group, entries)
}

func (q *Queue) reclaim(ctx context.Context, stream, group, consumer string, minIdle time.Duration, n int) ([]redis.XMessage, error) {
	var entries []redis.XMessage
	start := "0-0"
	for range reclaimScans {
		msgs, next, err := q.rdb.XAutoClaim(ctx, &redis.XAutoClaimArgs{
			Stream: stream, Group: group, Consumer: consumer, MinIdle: minIdle,
			Start: start, Count: int64(n - len(entries)),
		}).Result()
		if err != nil {
			return nil, fmt.Errorf("reclaim %s: %w", stream, err)
		}
		entries = append(entries, msgs...)
		if next == "0-0" || len(entries) >= n {
			break
		}
		start = next
	}
	return entries, nil
}

// Depth returns the stream's length: its backlog, because consumers delete
// what they ack.
func (q *Queue) Depth(ctx context.Context, stream string) (int64, error) {
	n, err := q.rdb.XLen(ctx, stream).Result()
	if err != nil {
		return 0, fmt.Errorf("depth of %s: %w", stream, err)
	}
	return n, nil
}

// Pending returns how many entries of the stream were delivered to group's
// consumers and not yet acked.
func (q *Queue) Pending(ctx context.Context, stream, group string) (int64, error) {
	p, err := q.rdb.XPending(ctx, stream, group).Result()
	if err != nil {
		return 0, fmt.Errorf("pending on %s: %w", stream, err)
	}
	return p.Count, nil
}

// parse turns entries into messages, removing poison entries.
func (q *Queue) parse(ctx context.Context, stream, group string, entries []redis.XMessage) ([]Msg, error) {
	msgs := make([]Msg, 0, len(entries))
	var poison []string
	for _, e := range entries {
		raw, _ := e.Values[fieldDelivery].(string)
		id, err := uuid.Parse(raw)
		if err != nil {
			poison = append(poison, e.ID)
			continue
		}
		msgs = append(msgs, Msg{StreamID: e.ID, DeliveryID: id})
	}
	return msgs, q.removePoison(ctx, stream, group, poison)
}

// EnqueueFanout adds broadcast chunks to StreamFanout. Like Enqueue, a partial
// failure is harmless: the sweeper's R6 re-adds chunks not marked enqueued.
func (q *Queue) EnqueueFanout(ctx context.Context, items []FanoutItem) error {
	for start := 0; start < len(items); start += writeChunk {
		chunk := items[start:min(start+writeChunk, len(items))]
		_, err := q.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
			for _, it := range chunk {
				p.XAdd(ctx, &redis.XAddArgs{Stream: StreamFanout, Values: []any{
					fieldNotification, it.NotificationID.String(), fieldChunk, strconv.Itoa(it.ChunkNo),
				}})
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("enqueue fanout: %w", err)
		}
	}
	return nil
}

// ReadFanout is Read for StreamFanout and GroupFanout.
func (q *Queue) ReadFanout(ctx context.Context, consumer string, n int, block time.Duration) ([]FanoutMsg, error) {
	entries, err := q.read(ctx, StreamFanout, GroupFanout, consumer, n, block)
	if err != nil {
		return nil, err
	}
	return q.parseFanout(ctx, entries)
}

// ReclaimFanout is Reclaim for StreamFanout and GroupFanout.
func (q *Queue) ReclaimFanout(ctx context.Context, consumer string, minIdle time.Duration, n int) ([]FanoutMsg, error) {
	entries, err := q.reclaim(ctx, StreamFanout, GroupFanout, consumer, minIdle, n)
	if err != nil {
		return nil, err
	}
	return q.parseFanout(ctx, entries)
}

// AckFanout acks and deletes one StreamFanout entry.
func (q *Queue) AckFanout(ctx context.Context, streamID string) error {
	return q.AckDel(ctx, StreamFanout, GroupFanout, []string{streamID})
}

func (q *Queue) parseFanout(ctx context.Context, entries []redis.XMessage) ([]FanoutMsg, error) {
	msgs := make([]FanoutMsg, 0, len(entries))
	var poison []string
	for _, e := range entries {
		rawID, _ := e.Values[fieldNotification].(string)
		rawNo, _ := e.Values[fieldChunk].(string)
		id, err1 := uuid.Parse(rawID)
		no, err2 := strconv.Atoi(rawNo)
		if err1 != nil || err2 != nil || no < 0 {
			poison = append(poison, e.ID)
			continue
		}
		msgs = append(msgs, FanoutMsg{StreamID: e.ID, FanoutItem: FanoutItem{NotificationID: id, ChunkNo: no}})
	}
	return msgs, q.removePoison(ctx, StreamFanout, GroupFanout, poison)
}

func (q *Queue) removePoison(ctx context.Context, stream, group string, poison []string) error {
	if len(poison) > 0 {
		// Nothing can process these, and left alone they'd be reclaimed for ever.
		q.log.ErrorContext(ctx, "removing malformed stream entries",
			slog.String("stream", stream), slog.Any("ids", poison))
		return q.AckDel(ctx, stream, group, poison)
	}
	return nil
}
