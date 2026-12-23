// Package queue owns every Redis key the system uses (PLAN §24.9).
//
// Only delivery IDs live in Redis; Postgres is the source of truth. Anything in
// here can be lost (a wipe, a failover to an empty replica) and the sweeper
// rebuilds it from Postgres, so no method here is the last line of defence for
// a delivery: an error means "the sweeper will get to it", never "lost".
//
// Single node only. The delayed-queue mover (mover.lua) is a Lua script that XADDs
// to streams it doesn't declare in KEYS, which Redis Cluster forbids. Cluster
// would need every queue key in one hash slot ({q}:sms:high), which defeats the
// point of sharding, or one mover per stream.
package queue

import (
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Key names and consumer groups.
const (
	GroupWorkers = "workers"   // consumes the delivery streams
	GroupFanout  = "fanout"    // consumes StreamFanout
	StreamFanout = "q:fanout"  // broadcast chunks to expand
	KeyDelayed   = "q:delayed" // sorted set: retries and near-future sends, score = due (Unix ms)
	// KeyEpoch marks a Redis that has been rebuilt from Postgres. Missing means
	// Redis is new or was wiped, and the sweeper must rebuild (A3).
	KeyEpoch = "q:epoch"

	fieldDelivery     = "d" // the one field of a delivery stream entry
	fieldNotification = "n" // StreamFanout: the broadcast
	fieldChunk        = "c" // StreamFanout: the chunk number
)

// writeChunk bounds one pipeline or variadic command, so a 3,000-row fan-out
// chunk doesn't become one huge request that blocks Redis.
const writeChunk = 500

// isolationOff is the runbook's isolation experiment (config
// PRIORITY_ISOLATION=false). The zero value keeps isolation on. It is set once
// at startup, before any goroutine enqueues; every process that enqueues
// (api and worker) must agree on it.
var isolationOff atomic.Bool

// SetPriorityIsolation turns priority isolation on (the default) or off. Off,
// StreamFor sends high-priority items to the bulk stream, so an OTP queues
// behind a broadcast and the high pools sit idle.
func SetPriorityIsolation(on bool) { isolationOff.Store(!on) }

// StreamFor names the stream an item for a channel and priority goes on:
// "q:sms:high".
func StreamFor(ch domain.Channel, p domain.Priority) string {
	if p == domain.PriorityHigh && isolationOff.Load() {
		p = domain.PriorityBulk
	}
	return streamName(ch, p)
}

// PoolStream names the stream the pool for a channel and priority reads. It
// ignores the isolation experiment, so with isolation off the high pools read
// an empty stream.
func PoolStream(ch domain.Channel, p domain.Priority) string { return streamName(ch, p) }

func streamName(ch domain.Channel, p domain.Priority) string {
	return "q:" + string(ch) + ":" + string(p)
}

// DeliveryStreams returns every delivery stream (each deliverable channel at
// each priority), for creating groups and reporting depth.
func DeliveryStreams() []string {
	var out []string
	for _, ch := range domain.DeliverableChannels() {
		for _, p := range []domain.Priority{domain.PriorityHigh, domain.PriorityBulk} {
			out = append(out, streamName(ch, p))
		}
	}
	return out
}

// Item is a delivery to put on a stream now.
type Item struct {
	Stream     string
	DeliveryID uuid.UUID
}

// DelayedItem is a delivery to put on its stream at Due.
type DelayedItem struct {
	Item
	Due time.Time
}

// Msg is a stream entry read by a consumer.
type Msg struct {
	StreamID   string // the entry ID, needed to ack it
	DeliveryID uuid.UUID
}

// FanoutItem is one broadcast chunk to expand into deliveries.
type FanoutItem struct {
	NotificationID uuid.UUID
	ChunkNo        int
}

// FanoutMsg is a StreamFanout entry read by a chunk worker.
type FanoutMsg struct {
	StreamID string
	FanoutItem
}

// Queue is the Redis side of the system. It is safe for concurrent use.
type Queue struct {
	rdb redis.UniversalClient
	log *slog.Logger
}

// New returns a Queue over rdb.
func New(rdb redis.UniversalClient, log *slog.Logger) *Queue {
	if rdb == nil || log == nil {
		panic("queue.New: nil dependency")
	}
	return &Queue{rdb: rdb, log: log}
}
