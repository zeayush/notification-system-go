package queue

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/zeayush/notification-system-go/internal/provider"
)

// keyChaos is the hash holding one provider's chaos settings: chaos:{name}
// with fields error_rate and latency_ms. Missing means no chaos. It is here
// because this package owns every Redis key (PLAN §24.9), and Redis is what
// every worker shares.
func keyChaos(name string) string { return "chaos:" + name }

const (
	fieldErrorRate = "error_rate"
	fieldLatencyMS = "latency_ms"
)

// Chaos implements provider.ChaosSource.
func (q *Queue) Chaos(ctx context.Context, name string) (provider.ChaosSettings, error) {
	h, err := q.rdb.HGetAll(ctx, keyChaos(name)).Result()
	if err != nil {
		return provider.ChaosSettings{}, fmt.Errorf("read chaos for %s: %w", name, err)
	}
	s, err := parseChaos(h)
	if err != nil {
		return provider.ChaosSettings{}, fmt.Errorf("chaos for %s: %w", name, err)
	}
	return s, nil
}

// SetChaos stores a provider's chaos settings for every worker; zero
// settings delete them.
func (q *Queue) SetChaos(ctx context.Context, name string, s provider.ChaosSettings) error {
	key := keyChaos(name)
	if !s.Active() {
		if err := q.rdb.Del(ctx, key).Err(); err != nil {
			return fmt.Errorf("clear chaos for %s: %w", name, err)
		}
		return nil
	}
	if err := q.rdb.HSet(ctx, key,
		fieldErrorRate, strconv.FormatFloat(s.ErrorRate, 'f', -1, 64),
		fieldLatencyMS, strconv.FormatInt(s.Latency.Milliseconds(), 10),
	).Err(); err != nil {
		return fmt.Errorf("set chaos for %s: %w", name, err)
	}
	return nil
}

// AllChaos returns the settings of each named provider, in one round trip.
func (q *Queue) AllChaos(ctx context.Context, names []string) (map[string]provider.ChaosSettings, error) {
	pipe := q.rdb.Pipeline()
	cmds := make([]*redis.MapStringStringCmd, len(names))
	for i, n := range names {
		cmds[i] = pipe.HGetAll(ctx, keyChaos(n))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, fmt.Errorf("read chaos: %w", err)
	}
	out := make(map[string]provider.ChaosSettings, len(names))
	for i, n := range names {
		s, err := parseChaos(cmds[i].Val())
		if err != nil {
			return nil, fmt.Errorf("chaos for %s: %w", n, err)
		}
		out[n] = s
	}
	return out, nil
}

func parseChaos(h map[string]string) (provider.ChaosSettings, error) {
	var s provider.ChaosSettings
	if v, ok := h[fieldErrorRate]; ok {
		r, err := strconv.ParseFloat(v, 64)
		if err != nil || r < 0 || r > 1 {
			return provider.ChaosSettings{}, fmt.Errorf("chaos %s = %q: want 0–1", fieldErrorRate, v)
		}
		s.ErrorRate = r
	}
	if v, ok := h[fieldLatencyMS]; ok {
		ms, err := strconv.Atoi(v)
		if err != nil || ms < 0 {
			return provider.ChaosSettings{}, fmt.Errorf("chaos %s = %q: want a whole number ≥ 0", fieldLatencyMS, v)
		}
		s.Latency = time.Duration(ms) * time.Millisecond
	}
	return s, nil
}
