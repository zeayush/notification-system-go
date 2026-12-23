package queue

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// DepthSource reports a stream's backlog. *Queue is one.
type DepthSource interface {
	Depth(ctx context.Context, stream string) (int64, error)
}

// WatermarkConfig sets the fan-out back-pressure thresholds, in stream entries
// summed over the watched streams.
type WatermarkConfig struct {
	High int64         // pause chunk workers at or above this (default 200,000)
	Low  int64         // resume at or below this (default 50,000)
	Poll time.Duration // how often a paused Wait re-reads the depth (default 500ms)
}

func (c WatermarkConfig) withDefaults() WatermarkConfig {
	if c.High <= 0 {
		c.High = 200_000
	}
	if c.Low <= 0 || c.Low >= c.High {
		c.Low = c.High / 4
	}
	if c.Poll <= 0 {
		c.Poll = 500 * time.Millisecond
	}
	return c
}

// Watermark stops a broadcast from burying the bulk streams (PLAN §9). Chunk
// workers call Wait before expanding a chunk; it holds them while the backlog
// is above the high watermark.
//
// Two thresholds, not one: once paused, workers stay paused until the backlog
// drains to the low watermark. With a single threshold every worker would
// resume the moment depth dipped below it, add four chunks, and pause again,
// oscillating around the line and re-reading depth on every chunk.
type Watermark struct {
	src     DepthSource
	streams []string
	cfg     WatermarkConfig

	mu     sync.Mutex
	paused bool
}

// NewWatermark watches the summed depth of streams.
func NewWatermark(src DepthSource, streams []string, cfg WatermarkConfig) *Watermark {
	if src == nil || len(streams) == 0 {
		panic("queue.NewWatermark: nil source or no streams")
	}
	return &Watermark{src: src, streams: streams, cfg: cfg.withDefaults()}
}

// Wait returns at once while the backlog is under the watermark; otherwise it
// blocks until the backlog drains to the low watermark or ctx ends. It returns
// how long it waited. A depth read error is returned as is: the caller should
// back off, because the writes it is about to make would fail too.
func (w *Watermark) Wait(ctx context.Context) (time.Duration, error) {
	start := time.Now()
	for {
		depth, err := w.depth(ctx)
		if err != nil {
			return time.Since(start), err
		}
		if !w.update(depth) {
			return time.Since(start), nil
		}
		t := time.NewTimer(w.cfg.Poll)
		select {
		case <-ctx.Done():
			t.Stop()
			return time.Since(start), ctx.Err()
		case <-t.C:
		}
	}
}

// update applies the hysteresis and reports whether workers should hold.
func (w *Watermark) update(depth int64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.paused && depth <= w.cfg.Low:
		w.paused = false
	case !w.paused && depth >= w.cfg.High:
		w.paused = true
	}
	return w.paused
}

func (w *Watermark) depth(ctx context.Context) (int64, error) {
	var (
		total int64
		errs  []error
	)
	for _, s := range w.streams {
		n, err := w.src.Depth(ctx, s)
		errs = append(errs, err)
		total += n
	}
	return total, errors.Join(errs...)
}

// BulkStreams returns the bulk delivery streams: the ones fan-out writes to.
func BulkStreams() []string {
	out := make([]string, 0, len(domain.DeliverableChannels()))
	for _, ch := range domain.DeliverableChannels() {
		out = append(out, StreamFor(ch, domain.PriorityBulk))
	}
	return out
}
