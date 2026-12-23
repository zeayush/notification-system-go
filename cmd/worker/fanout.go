package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/zeayush/notification-system-go/internal/config"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/fanout"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/platform/redisx"
	"github.com/zeayush/notification-system-go/internal/platform/run"
	"github.com/zeayush/notification-system-go/internal/queue"
	"github.com/zeayush/notification-system-go/internal/store/postgres"
	"github.com/zeayush/notification-system-go/internal/template"
)

// fanoutLoops builds the fan-out role's loops: the planner, the chunk workers
// and the finaliser. The planner and finaliser are safe on every replica (SKIP
// LOCKED, an advisory lock); chunk workers share StreamFanout's group.
func fanoutLoops(cfg config.Config, st *postgres.Store, q *queue.Queue, clk clock.Clock, consumer string,
	log *slog.Logger, loops *run.Metrics, reg prometheus.Registerer,
) []func(context.Context) error {
	m := fanout.NewMetrics(reg)
	fc := cfg.Fanout

	// The same bridge as cmd/api's dispatch.TxRunner: Go has no variance, so
	// *postgres.Tx is adapted to fanout.PlanTx here, and fanout imports no store.
	runPlan := fanout.PlanRunner(func(ctx context.Context, fn func(fanout.PlanTx, domain.Notification) error) (bool, error) {
		return st.WithPlan(ctx, func(tx *postgres.Tx, n domain.Notification) error { return fn(tx, n) })
	})
	planner := fanout.NewPlanner(runPlan, st, q, fanout.PlannerConfig{Chunk: fc.Chunk, Poll: fc.PlanPoll}, log, loops, m)

	watermark := queue.NewWatermark(q, queue.BulkStreams(), queue.WatermarkConfig{
		High: fc.HighWatermark, Low: fc.LowWatermark, Poll: 500 * time.Millisecond,
	})
	chunker := fanout.NewChunker(st, q, watermark, template.NewCatalog(st, clk), ids.V7{}, consumer, fanout.ChunkerConfig{
		Workers: fc.Workers, Block: redisx.XReadBlock,
		ReclaimEvery: cfg.Worker.ReclaimEvery, ReclaimIdle: cfg.Worker.ReclaimIdle,
		MaxAttempts: cfg.Retry.MaxAttempts, CacheTTL: time.Minute,
	}, log, m)

	finaliser := fanout.NewFinaliser(st, fanout.FinaliserConfig{
		LockKey: postgres.LockCompletion, Interval: fc.FinaliseEvery, CancelBatch: fc.CancelBatch, Pause: 50 * time.Millisecond,
	}, log, loops, m)

	return []func(context.Context) error{planner.Run, chunker.Run, finaliser.Run}
}
