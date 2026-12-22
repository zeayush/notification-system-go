package worker

import (
	"context"
	"fmt"
	"log/slog"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/queue"
)

const (
	// maxFlushBatch bounds one ApplyOutcomes transaction.
	maxFlushBatch = 500
	// finalFlushTimeout bounds the flush at shutdown; cmd/worker's ceiling is 25s.
	finalFlushTimeout = 10 * time.Second
	// maxLastError bounds deliveries.last_error.
	maxLastError = 1024

	flushBackoffMin = 100 * time.Millisecond
	flushBackoffMax = 5 * time.Second
)

// writer batches a pool's outcomes into few transactions, then makes retries
// visible and acks the stream entries (A6).
//
// A flush is, in this order:
//
//  1. Delay the RETRY outcomes (ZADD). First, because a delayed entry for a
//     row whose outcome then fails to commit is harmless: the claim refuses
//     it while the lease holds, and after that it's a legitimate retry.
//  2. ApplyOutcomes: one transaction, fenced by attempt (A1).
//  3. AckDel the batch's stream entries, only now that the outcome is durable.
//  4. Release the batch's semaphore permits to the reader.
//
// A failed flush keeps its batch and retries with backoff. While it does, the
// writer stops reading outcomes; the senders block on the full outcomes
// channel; the reader can't get permits and stops reading; Redis keeps the
// backlog. Backpressure all the way up, with no extra code. If the database
// stays down longer than the lease, other workers may reclaim these rows;
// the fence then rejects this writer's outcomes, which are counted as stale
// rather than misapplied.
type writer struct {
	store      deliveryStore
	streams    streams
	stream     string
	channel    domain.Channel
	priority   domain.Priority
	flushEvery time.Duration // 0: flush every outcome (high priority)
	maxBatch   int
	release    func(n int)
	log        *slog.Logger
	metrics    *Metrics

	// stuck is a batch whose flush was interrupted by shutdown; the final
	// flush resumes it before anything else.
	stuck *pending
}

// pending is a batch being flushed and how far it got, so a retry resumes
// rather than repeating a step that succeeded. Repeating Delay is harmless.
// Repeating ApplyOutcomes is not: the rows are no longer SENDING, so the fence
// rejects every outcome and each would be recorded as a stale duplicate.
type pending struct {
	outs    []domain.Outcome
	delayed bool
	applied map[uuid.UUID]bool // nil until ApplyOutcomes succeeds
}

// run consumes outcomes until in is closed, then flushes what's left with a
// detached context (ctx is already cancelled by then).
func (w *writer) run(ctx context.Context, in <-chan domain.Outcome) error {
	var buf []domain.Outcome
	// Armed by the first outcome of a batch, so none waits longer than flushEvery.
	timer := time.NewTimer(time.Hour)
	timer.Stop() // Go ≥ 1.23: no stale tick can be received after Stop
	defer timer.Stop()

	for {
		select {
		case o, ok := <-in:
			if !ok {
				return w.finalFlush(ctx, buf)
			}
			buf = append(buf, prepare(o))
			switch {
			case w.flushEvery == 0 || len(buf) >= w.maxBatch:
				timer.Stop()
				buf = w.flushAll(ctx, buf)
			case len(buf) == 1:
				timer.Reset(w.flushEvery)
			}
		case <-timer.C:
			buf = w.flushAll(ctx, buf)
		}
	}
}

// flushAll flushes buf in batches of maxBatch and returns what's left: nothing,
// unless shutdown interrupted it, in which case everything waits for the
// final flush.
func (w *writer) flushAll(ctx context.Context, buf []domain.Outcome) []domain.Outcome {
	for len(buf) > 0 {
		if ctx.Err() != nil || w.stuck != nil {
			return buf
		}
		n := min(len(buf), w.maxBatch)
		p := &pending{outs: buf[:n:n]}
		if !w.flushWithRetry(ctx, p) {
			w.stuck = p
			return buf[n:]
		}
		buf = buf[n:]
	}
	return nil
}

func (w *writer) finalFlush(ctx context.Context, buf []domain.Outcome) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalFlushTimeout)
	defer cancel()
	if p := w.stuck; p != nil {
		if !w.flushWithRetry(ctx, p) {
			return w.unflushed(len(p.outs)+len(buf), ctx.Err())
		}
		w.stuck = nil
	}
	if rest := w.flushAll(ctx, buf); len(rest) > 0 || w.stuck != nil {
		n := len(rest)
		if w.stuck != nil {
			n += len(w.stuck.outs)
		}
		return w.unflushed(n, ctx.Err())
	}
	return nil
}

func (w *writer) unflushed(n int, err error) error {
	// Not lost: the rows stay SENDING, their leases expire, and the sweeper
	// re-queues them (R2). The cost is a resend of messages that went out.
	return fmt.Errorf("final flush of %s: %d outcomes not recorded; their rows are recovered after the lease: %w",
		w.stream, n, err)
}

// flushWithRetry flushes p, retrying with backoff until it succeeds (true)
// or ctx is done (false, with p's progress kept for a later attempt).
func (w *writer) flushWithRetry(ctx context.Context, p *pending) bool {
	wait := flushBackoffMin
	for attempt := 1; ; attempt++ {
		err := w.flush(ctx, p)
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		w.metrics.flushErrors.WithLabelValues(string(w.channel), string(w.priority)).Inc()
		w.log.WarnContext(ctx, "outcome flush failed; retrying",
			slog.String(logging.KeyStream, w.stream), slog.Int("outcomes", len(p.outs)),
			slog.Int(logging.KeyAttempt, attempt), slog.Duration("retry_in", wait), logging.Err(err))
		if !sleep(ctx, wait) {
			return false
		}
		wait = min(2*wait, flushBackoffMax)
	}
}

func (w *writer) flush(ctx context.Context, p *pending) error {
	if !p.delayed {
		var retries []queue.DelayedItem
		for _, o := range p.outs {
			if o.Next == domain.StatusRetry {
				retries = append(retries, queue.DelayedItem{
					Item: queue.Item{Stream: w.stream, DeliveryID: o.DeliveryID}, Due: o.NextAttemptAt,
				})
			}
		}
		if len(retries) > 0 {
			if err := w.streams.Delay(ctx, retries); err != nil {
				return fmt.Errorf("delay retries: %w", err)
			}
		}
		p.delayed = true
	}

	if p.applied == nil {
		ids, err := w.store.ApplyOutcomes(ctx, p.outs)
		if err != nil {
			return fmt.Errorf("apply outcomes: %w", err)
		}
		p.applied = make(map[uuid.UUID]bool, len(ids))
		for _, id := range ids {
			p.applied[id] = true
		}
	}

	acks := make([]string, 0, len(p.outs))
	for _, o := range p.outs {
		if o.StreamID != "" {
			acks = append(acks, o.StreamID)
		}
	}
	if err := w.streams.AckDel(ctx, w.stream, queue.GroupWorkers, acks); err != nil {
		return fmt.Errorf("ack outcomes: %w", err)
	}

	w.release(len(p.outs))
	now := time.Now()
	for _, o := range p.outs {
		w.metrics.observeOutcome(w.channel, w.priority, o, p.applied[o.DeliveryID], now)
	}
	return nil
}

// prepare makes an outcome safe to store: last_error comes from provider
// messages, which can echo addresses (A12), and can be arbitrarily long.
func prepare(o domain.Outcome) domain.Outcome {
	o.LastError = truncateUTF8(logging.Scrub(o.LastError), maxLastError)
	return o
}

// truncateUTF8 cuts s to at most n bytes without splitting a rune.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// sleep waits for d or until ctx is done, and reports whether it waited the
// whole time.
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
