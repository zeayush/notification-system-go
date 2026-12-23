package worker

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/semaphore"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/queue"
)

// storeTimeout bounds one claim or ack made on behalf of entries already read.
const storeTimeout = 10 * time.Second

// PoolConfig configures one pool.
type PoolConfig struct {
	Channel  domain.Channel
	Priority domain.Priority
	// Size is the number of sender goroutines.
	Size int
	// Batch is how many entries are read, and rows claimed, at once (CLAIM_BATCH).
	Batch int
	// Block is how long a read waits for entries (redisx.XReadBlock).
	Block time.Duration
	Lease time.Duration
	Skew  time.Duration
	// ReclaimEvery and ReclaimIdle drive XAUTOCLAIM. ReclaimIdle must be well
	// above claim + send + flush for a healthy entry, or pools keep taking
	// each other's in-flight entries (harmless, thanks to the claim, but wasted).
	ReclaimEvery time.Duration
	ReclaimIdle  time.Duration
	// FlushEvery is the writer's batching window; 0 flushes every outcome.
	FlushEvery time.Duration
}

// Pool processes one stream: one (channel, priority). A high pool never reads
// a bulk stream: priority isolation holds by construction, not by a check.
//
//	reader ──┐                 ┌─► sender ─┐
//	         ├─► jobs (claimed)├─► sender ─┼─► outcomes ─► writer ─► PG, ZADD, XACK
//	reclaimer┘                 └─► sender ─┘
//
// A weighted semaphore of 2×Batch permits bounds the entries in flight: the
// reader takes Batch before each read and returns what it didn't use; each
// claimed delivery holds one until the writer has flushed its outcome.
type Pool struct {
	cfg      PoolConfig
	stream   string
	consumer string
	store    deliveryStore
	streams  streams
	proc     processor
	log      *slog.Logger
	metrics  *Metrics
}

// NewPool returns a pool. consumerPrefix identifies the process
// ("{hostname}-{pid}", PLAN §24.4); the pool appends its channel and priority,
// which keeps the consumer name stable for the process's life and unique
// across restarts.
func NewPool(cfg PoolConfig, consumerPrefix string, st deliveryStore, s streams, p processor,
	log *slog.Logger, m *Metrics,
) *Pool {
	if st == nil || s == nil || p == nil || log == nil || m == nil {
		panic("worker.NewPool: nil dependency")
	}
	if cfg.Size < 1 || cfg.Batch < 1 || cfg.Block <= 0 || cfg.Lease <= 0 || cfg.ReclaimEvery <= 0 || cfg.ReclaimIdle <= 0 {
		panic(fmt.Sprintf("worker.NewPool: invalid config %+v", cfg))
	}
	stream := queue.PoolStream(cfg.Channel, cfg.Priority)
	return &Pool{
		cfg:      cfg,
		stream:   stream,
		consumer: consumerPrefix + "-" + string(cfg.Channel) + "-" + string(cfg.Priority),
		store:    st,
		streams:  s,
		proc:     p,
		log:      log.With(slog.String(logging.KeyStream, stream)),
		metrics:  m,
	}
}

// Run processes the stream until ctx is cancelled, then drains (PLAN §24.6):
// intake stops; jobs is closed; senders finish what was claimed; outcomes is
// closed; the writer flushes and acks. Every channel has exactly one closer,
// and each is closed only after all its senders have returned.
func (p *Pool) Run(ctx context.Context) error {
	jobs := make(chan domain.ClaimedDelivery, p.cfg.Batch)
	outcomes := make(chan domain.Outcome, p.cfg.Batch)
	sem := semaphore.NewWeighted(int64(2 * p.cfg.Batch))

	w := &writer{
		store:      p.store,
		streams:    p.streams,
		stream:     p.stream,
		channel:    p.cfg.Channel,
		priority:   p.cfg.Priority,
		flushEvery: p.cfg.FlushEvery,
		maxBatch:   maxFlushBatch,
		release:    func(n int) { sem.Release(int64(n)) },
		log:        p.log,
		metrics:    p.metrics,
	}
	done := make(chan error, 1)
	go func() { done <- w.run(ctx, outcomes) }() // joined below via done

	var intake, senders sync.WaitGroup
	intake.Go(func() { p.readLoop(ctx, sem, jobs) })
	intake.Go(func() { p.reclaimLoop(ctx, sem, jobs) })
	for range p.cfg.Size {
		senders.Go(func() {
			for d := range jobs {
				outcomes <- p.proc.Process(ctx, d)
			}
		})
	}
	p.log.InfoContext(ctx, "pool started", slog.Int("senders", p.cfg.Size), slog.String("consumer", p.consumer))

	intake.Wait()
	close(jobs)
	senders.Wait()
	close(outcomes)
	err := <-done
	p.log.InfoContext(ctx, "pool stopped")
	return err
}

func (p *Pool) readLoop(ctx context.Context, sem *semaphore.Weighted, jobs chan<- domain.ClaimedDelivery) {
	wait := flushBackoffMin
	for {
		if err := sem.Acquire(ctx, int64(p.cfg.Batch)); err != nil {
			return // ctx cancelled
		}
		msgs, err := p.streams.Read(ctx, p.stream, queue.GroupWorkers, p.consumer, p.cfg.Batch, p.cfg.Block)
		if err == nil {
			sem.Release(int64(p.cfg.Batch - len(msgs)))
			err = p.dispatch(ctx, sem, msgs, jobs)
		} else {
			sem.Release(int64(p.cfg.Batch))
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			p.log.WarnContext(ctx, "read failed; backing off", slog.Duration("retry_in", wait), logging.Err(err))
			if !sleep(ctx, wait) {
				return
			}
			wait = min(2*wait, flushBackoffMax)
			continue
		}
		wait = flushBackoffMin
	}
}

// reclaimLoop takes over entries a dead or stuck consumer left pending.
// XREADGROUP ">" never returns them again; this is the only way back to them.
// It also picks up this pool's own entries whose claim failed.
func (p *Pool) reclaimLoop(ctx context.Context, sem *semaphore.Weighted, jobs chan<- domain.ClaimedDelivery) {
	t := time.NewTicker(p.cfg.ReclaimEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := sem.Acquire(ctx, int64(p.cfg.Batch)); err != nil {
			return
		}
		msgs, err := p.streams.Reclaim(ctx, p.stream, queue.GroupWorkers, p.consumer, p.cfg.ReclaimIdle, p.cfg.Batch)
		if err != nil {
			sem.Release(int64(p.cfg.Batch))
			if ctx.Err() == nil {
				p.log.WarnContext(ctx, "reclaim failed", logging.Err(err))
			}
			continue
		}
		sem.Release(int64(p.cfg.Batch - len(msgs)))
		if len(msgs) > 0 {
			p.log.InfoContext(ctx, "reclaimed idle entries", slog.Int("entries", len(msgs)))
		}
		if err := p.dispatch(ctx, sem, msgs, jobs); err != nil && ctx.Err() == nil {
			p.log.WarnContext(ctx, "dispatch of reclaimed entries failed", logging.Err(err))
		}
	}
}

// dispatch claims the rows behind msgs, acks the entries that need no send,
// and hands the claimed deliveries to the senders. The caller holds one
// permit per message.
//
// It runs detached from ctx: entries already read should be claimed and
// handed over even if shutdown starts now. That can't block shutdown, because
// the senders keep draining jobs until intake has returned.
func (p *Pool) dispatch(ctx context.Context, sem *semaphore.Weighted, msgs []queue.Msg, jobs chan<- domain.ClaimedDelivery) error {
	if len(msgs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()

	ids := make([]uuid.UUID, 0, len(msgs))
	seen := make(map[uuid.UUID]bool, len(msgs))
	for _, m := range msgs {
		if !seen[m.DeliveryID] {
			seen[m.DeliveryID] = true
			ids = append(ids, m.DeliveryID)
		}
	}
	claimed, err := p.store.ClaimBatch(ctx, ids, p.cfg.Lease, p.cfg.Skew)
	if err != nil {
		// Don't ack: the entries stay pending and the reclaimer retries them.
		sem.Release(int64(len(msgs)))
		return fmt.Errorf("claim %d deliveries: %w", len(ids), err)
	}

	byID := make(map[uuid.UUID]domain.ClaimedDelivery, len(claimed))
	for _, d := range claimed {
		byID[d.ID] = d
	}
	var (
		ready []domain.ClaimedDelivery
		acks  []string
	)
	for _, m := range msgs {
		d, ok := byID[m.DeliveryID]
		if !ok {
			// Settled, cancelled, not due yet (A2: it is in the delayed set or
			// will be), leased by another worker, or a duplicate entry for a
			// delivery already matched above (the sweeper may add duplicates).
			acks = append(acks, m.StreamID)
			continue
		}
		delete(byID, m.DeliveryID) // a second entry for the same ID is acked
		d.StreamID = m.StreamID
		ready = append(ready, d)
	}

	if len(acks) > 0 {
		p.metrics.unclaimed.WithLabelValues(string(p.cfg.Channel), string(p.cfg.Priority)).Add(float64(len(acks)))
		if err := p.streams.AckDel(ctx, p.stream, queue.GroupWorkers, acks); err != nil {
			// They'll be reclaimed, fail to claim again, and be acked then.
			p.log.WarnContext(ctx, "ack of unclaimed entries failed", slog.Int("entries", len(acks)), logging.Err(err))
		}
		sem.Release(int64(len(acks)))
	}
	for _, d := range ready {
		jobs <- d
	}
	return nil
}
