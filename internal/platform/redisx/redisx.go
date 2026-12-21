// Package redisx opens the Redis client with timeouts that suit stream consumers.
package redisx

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// XReadBlock is how long a worker's XREADGROUP blocks waiting for entries.
const XReadBlock = 2 * time.Second

const (
	dialTimeout = 2 * time.Second
	// readTimeout must stay above XReadBlock: a read deadline shorter than the
	// block time turns every idle XREADGROUP into a client-side timeout error.
	readTimeout  = XReadBlock + time.Second
	writeTimeout = 2 * time.Second
	pingTimeout  = 2 * time.Second
)

// Config is what Open needs.
type Config struct {
	URL      string
	PoolSize int // 0 = go-redis default (10 × GOMAXPROCS)
}

// Open parses c and returns a client.
//
// A bad URL returns (nil, err): that's a configuration error. A failed ping
// returns the client **and** the error, because the API must start while Redis
// is down (PLAN §8 step 7); the caller decides whether that is fatal. go-redis
// reconnects on its own once Redis is back.
func Open(ctx context.Context, c Config) (*redis.Client, error) {
	opt, err := redis.ParseURL(c.URL)
	if err != nil {
		return nil, fmt.Errorf("parse redis url: %w", err)
	}
	opt.DialTimeout = dialTimeout
	opt.ReadTimeout = readTimeout
	opt.WriteTimeout = writeTimeout
	if c.PoolSize > 0 {
		opt.PoolSize = c.PoolSize
	}
	client := redis.NewClient(opt)

	pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		return client, fmt.Errorf("ping redis: %w", err)
	}
	return client, nil
}
