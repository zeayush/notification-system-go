package fanout

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/dispatch"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/prefs"
	"github.com/zeayush/notification-system-go/internal/queue"
)

// ChunkerConfig tunes the chunk workers.
type ChunkerConfig struct {
	// Workers is how many chunks are expanded at once (4). It bounds memory
	// and the load on Postgres: each chunk is one read and one insert of up to
	// Chunk × channels rows.
	Workers int
	// Block is how long a read waits for entries (redisx.XReadBlock).
	Block time.Duration
	// ReclaimEvery and ReclaimIdle drive XAUTOCLAIM of entries a dead worker
	// left pending. ReclaimIdle must be well above one chunk's processing time.
	ReclaimEvery, ReclaimIdle time.Duration
	// MaxAttempts per channel, as for transactional sends.
	MaxAttempts map[domain.Channel]int
	// CacheTTL is how long a broadcast's row is reused across its chunks (1m).
	CacheTTL time.Duration
}

// Chunker expands chunks into deliveries (PLAN §9 "Chunk worker", A4, A7).
//
// Crash table: every row ends with exact counts, because each step is
// idempotent and the next one re-derives its input from Postgres.
//
//	crash after          state                                  recovery
//	read .. decide       chunk PENDING, entry pending           reclaim → run again
//	CommitChunk          chunk COMMITTED, rows inserted         reclaim (or R7): CommitChunk
//	                                                              returns the PENDING rows, enqueue
//	Enqueue              chunk COMMITTED, entries in streams    same; duplicate entries are harmless
//	FinishChunk          chunk ENQUEUED                         reclaim: CommitChunk → Skipped; ack
type Chunker struct {
	store     ChunkStore
	queue     FanoutQueue
	watermark Waiter
	catalog   Catalog
	ids       ids.Gen
	consumer  string
	cfg       ChunkerConfig
	log       *slog.Logger
	metrics   *Metrics

	mu    sync.Mutex
	cache map[uuid.UUID]cachedBroadcast
}

type cachedBroadcast struct {
	n       domain.Notification
	expires time.Time
}

// NewChunker returns a Chunker reading StreamFanout as consumer.
func NewChunker(st ChunkStore, q FanoutQueue, w Waiter, cat Catalog, gen ids.Gen, consumer string,
	cfg ChunkerConfig, log *slog.Logger, m *Metrics,
) *Chunker {
	if st == nil || q == nil || w == nil || cat == nil || gen == nil || log == nil || m == nil || consumer == "" {
		panic("fanout.NewChunker: nil dependency")
	}
	if cfg.Workers < 1 || cfg.Block <= 0 || cfg.ReclaimEvery <= 0 || cfg.ReclaimIdle <= 0 || cfg.CacheTTL <= 0 {
		panic(fmt.Sprintf("fanout.NewChunker: invalid config %+v", cfg))
	}
	return &Chunker{
		store: st, queue: q, watermark: w, catalog: cat, ids: gen, consumer: consumer, cfg: cfg,
		log: log.With(slog.String("loop", "chunker")), metrics: m, cache: make(map[uuid.UUID]cachedBroadcast),
	}
}

// Run runs cfg.Workers readers and one reclaimer until ctx is done. A chunk in
// progress at shutdown is abandoned unacked; another worker reclaims it.
func (c *Chunker) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	for range c.cfg.Workers {
		wg.Go(func() { c.readLoop(ctx) })
	}
	wg.Go(func() { c.reclaimLoop(ctx) })
	wg.Wait()
	return nil
}

const (
	readBackoffMin = 100 * time.Millisecond
	readBackoffMax = 5 * time.Second
)

func (c *Chunker) readLoop(ctx context.Context) {
	wait := readBackoffMin
	for ctx.Err() == nil {
		// Back-pressure before the read, not after: an entry held while the
		// streams drain would sit pending and be reclaimed by another worker.
		err := c.hold(ctx)
		var msgs []queue.FanoutMsg
		if err == nil {
			msgs, err = c.queue.ReadFanout(ctx, c.consumer, 1, c.cfg.Block)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			c.log.WarnContext(ctx, "fanout read failed; backing off", slog.Duration("retry_in", wait), logging.Err(err))
			if !sleep(ctx, wait) {
				return
			}
			wait = min(2*wait, readBackoffMax)
			continue
		}
		wait = readBackoffMin
		for _, m := range msgs {
			c.handle(ctx, m)
		}
	}
}

func (c *Chunker) reclaimLoop(ctx context.Context) {
	t := time.NewTicker(c.cfg.ReclaimEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		msgs, err := c.queue.ReclaimFanout(ctx, c.consumer, c.cfg.ReclaimIdle, c.cfg.Workers)
		if err != nil {
			if ctx.Err() == nil {
				c.log.WarnContext(ctx, "fanout reclaim failed", logging.Err(err))
			}
			continue
		}
		for _, m := range msgs {
			if c.hold(ctx) != nil {
				break // left pending; reclaimed again later
			}
			c.handle(ctx, m)
		}
	}
}

func (c *Chunker) hold(ctx context.Context) error {
	waited, err := c.watermark.Wait(ctx)
	c.metrics.backpressure.Add(waited.Seconds())
	return err
}

// handle processes one entry and acks it once the chunk is done. A failed
// chunk stays pending and is retried by the reclaimer; an entry naming a chunk
// that doesn't exist can never succeed and is dropped.
func (c *Chunker) handle(ctx context.Context, m queue.FanoutMsg) {
	log := c.log.With(slog.String("notification_id", m.NotificationID.String()), slog.Int("chunk", m.ChunkNo))
	err := c.process(ctx, m.FanoutItem)
	switch {
	case err == nil:
	case errors.Is(err, domain.ErrNotFound):
		c.metrics.chunks.WithLabelValues("failed").Inc()
		log.ErrorContext(ctx, "fanout entry for an unknown chunk; dropping it", logging.Err(err))
	default:
		c.metrics.chunks.WithLabelValues("failed").Inc()
		if ctx.Err() == nil {
			log.WarnContext(ctx, "chunk failed; it will be retried", logging.Err(err))
		}
		return
	}
	if err := c.queue.AckFanout(ctx, m.StreamID); err != nil && ctx.Err() == nil {
		// Harmless: the entry is reclaimed and CommitChunk says Skipped.
		log.WarnContext(ctx, "fanout ack failed", logging.Err(err))
	}
}

// process expands one chunk. Every step re-reads what it needs, so it can run
// any number of times for the same chunk (see the crash table on Chunker).
func (c *Chunker) process(ctx context.Context, it queue.FanoutItem) error {
	start := time.Now()
	n, err := c.broadcast(ctx, it.NotificationID)
	if err != nil {
		return err
	}

	var ds []domain.Delivery
	// A cancelled broadcast needs no recipients: CommitChunk closes the chunk.
	// The cached status may be stale the other way (cancelled since), which
	// CommitChunk also handles (A7).
	if n.Status != domain.NotificationCancelling && n.Status != domain.NotificationCancelled {
		chunk, err := c.store.Chunk(ctx, domain.ChunkRef{NotificationID: n.ID, ChunkNo: it.ChunkNo})
		if err != nil {
			return err
		}
		// The pinned version: a template published mid-broadcast must not
		// change which channels later chunks get (PLAN §22).
		meta, err := c.catalog.Version(ctx, n.TemplateKey, n.TemplateVersion)
		if err != nil {
			return err
		}
		recipients, err := c.store.ChunkRecipients(ctx, n, chunk)
		if err != nil {
			return err
		}
		ds = c.decide(n, meta, recipients)
	}

	res, err := c.store.CommitChunk(ctx, n.ID, it.ChunkNo, ds)
	if err != nil {
		return err
	}
	if res.Skipped {
		c.metrics.chunks.WithLabelValues("skipped").Inc()
		return nil
	}
	c.metrics.rows.Add(float64(res.Created))
	if err := c.queue.Enqueue(ctx, items(res.Pending)); err != nil {
		return err // the chunk stays COMMITTED: the retry, or R7, enqueues again
	}
	if _, err := c.store.FinishChunk(ctx, n.ID, it.ChunkNo); err != nil {
		return err
	}
	c.metrics.chunks.WithLabelValues("done").Inc()
	c.metrics.chunkSeconds.Observe(time.Since(start).Seconds())
	return nil
}

// decide runs the preference rules for each recipient: the same
// implementation as a transactional send, so the rules live in one place.
// Microseconds per user; one rule set is worth more than the CPU SQL would
// save. SKIPPED rows are inserted too: "why didn't user X get it?" has an
// answer (PLAN §9).
func (c *Chunker) decide(n domain.Notification, meta domain.TemplateMeta, rs []domain.ChunkRecipient) []domain.Delivery {
	channels := n.Channels
	if channels == nil {
		channels = meta.DefaultChannels
	}
	sources := dispatch.HasSource(meta)
	out := make([]domain.Delivery, 0, len(rs)*len(channels))
	for _, r := range rs {
		decisions := prefs.Resolve(prefs.Input{
			Channels: channels, Category: meta.Category, HasSource: sources, State: r.State,
		})
		for _, dec := range decisions {
			out = append(out, domain.Delivery{
				ID:             c.ids.New(),
				NotificationID: n.ID,
				UserID:         r.UserID,
				Channel:        dec.Channel,
				Priority:       domain.PriorityBulk,
				Status:         dec.Status,
				SkipReason:     dec.Reason,
				Address:        dec.Address,
				MaxAttempts:    max(1, c.cfg.MaxAttempts[dec.Channel]),
				// NextAttemptAt and EnqueuedAt are the database's now() (A4, A11).
			})
		}
	}
	return out
}

// broadcast returns the broadcast's row, cached for CacheTTL: a 1,000-chunk
// broadcast would otherwise read it 1,000 times. Only the status can change,
// and CommitChunk re-checks it under lock.
func (c *Chunker) broadcast(ctx context.Context, id uuid.UUID) (domain.Notification, error) {
	now := time.Now()
	c.mu.Lock()
	e, ok := c.cache[id]
	c.mu.Unlock()
	if ok && now.Before(e.expires) {
		return e.n, nil
	}
	n, err := c.store.Broadcast(ctx, id, nil)
	if err != nil {
		return domain.Notification{}, err
	}
	c.mu.Lock()
	for k, v := range c.cache { // a handful of entries: broadcasts in flight
		if now.After(v.expires) {
			delete(c.cache, k)
		}
	}
	c.cache[id] = cachedBroadcast{n: n, expires: now.Add(c.cfg.CacheTTL)}
	c.mu.Unlock()
	return n, nil
}

func items(refs []domain.QueuedRef) []queue.Item {
	out := make([]queue.Item, len(refs))
	for i, r := range refs {
		out[i] = queue.Item{Stream: queue.StreamFor(r.Channel, r.Priority), DeliveryID: r.ID}
	}
	return out
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
