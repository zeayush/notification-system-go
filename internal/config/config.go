// Package config reads the process environment once, at start-up, into typed and
// validated structs. No other package reads environment variables.
//
// "Parse, don't validate": after Load returns, the rest of the program can't see
// an invalid configuration.
//
// Sections for later components (fan-out, tracking, FCM, SMTP, SMS, breaker)
// are added with the code that reads them.
package config

import (
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/platform/pg"
	"github.com/zeayush/notification-system-go/internal/platform/redisx"
)

// Secret is a configuration value that must never be printed or logged.
// Every formatting path (%v, %s, %q, %#v, slog, JSON) yields "[redacted]".
type Secret string

const redacted = "[redacted]"

// String implements fmt.Stringer.
func (Secret) String() string { return redacted }

// GoString implements fmt.GoStringer, so %#v doesn't print the raw value.
func (Secret) GoString() string { return redacted }

// LogValue implements slog.LogValuer.
func (Secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalText implements encoding.TextMarshaler, which JSON encoding uses too.
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// Reveal returns the raw value. Call it only where the secret is used.
func (s Secret) Reveal() string { return string(s) }

// Config is the whole process configuration.
type Config struct {
	HTTPAddr    string
	PublicURL   string
	MetricsAddr string
	LogFormat   string
	LogLevel    slog.Level

	// ShutdownDrain is how long /readyz reports 503 before the listener closes,
	// so the load balancer stops routing to this replica first (A17).
	ShutdownDrain time.Duration
	// RequestTimeout is the per-request context deadline (A17).
	RequestTimeout time.Duration
	// PhoneDefaultRegion parses numbers given without a country code ("IN").
	PhoneDefaultRegion string

	PG     PGConfig
	Redis  RedisConfig
	Retry  RetryConfig
	Sweep  SweepConfig
	Worker WorkerConfig

	// AdminBootstrapKey, if set, is the key cmd/migrate gives the first admin client.
	AdminBootstrapKey Secret
}

// PGConfig configures the Postgres pool.
type PGConfig struct {
	URL              Secret // contains the password
	MaxConns         int32
	StatementTimeout time.Duration
}

// Pool returns the settings for pg.Open. appName shows in pg_stat_activity.
func (c PGConfig) Pool(appName string) pg.Config {
	return pg.Config{
		URL:              c.URL.Reveal(),
		MaxConns:         c.MaxConns,
		StatementTimeout: c.StatementTimeout,
		AppName:          appName,
	}
}

// RedisConfig configures the Redis client.
type RedisConfig struct {
	URL      Secret // may contain a password
	PoolSize int
}

// Options returns the settings for redisx.Open.
func (c RedisConfig) Options() redisx.Config {
	return redisx.Config{URL: c.URL.Reveal(), PoolSize: c.PoolSize}
}

// RetryConfig bounds delivery attempts. The send path stamps MaxAttempts on
// each delivery row when it's planned; the worker backs off between attempts
// with full jitter: a random delay in [0, min(Cap, Base·2^(attempt-1))].
type RetryConfig struct {
	MaxAttempts map[domain.Channel]int
	Base        time.Duration
	Cap         time.Duration
}

// SweepConfig configures the repair sweeper (A3). The send path uses Horizon
// too: a send_at beyond it is stored SCHEDULED, with nothing in Redis, and the
// sweeper promotes it when it comes within the horizon.
type SweepConfig struct {
	Horizon  time.Duration
	Interval time.Duration
	// EnqueueGrace is how long R1 leaves a never-enqueued row alone after it
	// became due, so it doesn't race the send path's own XADD after commit.
	EnqueueGrace time.Duration
	// StaleAfter is R5's threshold. It must be well above any healthy
	// backlog's age, or R5 re-adds entries that are merely waiting.
	StaleAfter time.Duration
	// Batch is the page size of every rule's query.
	Batch int
	// PassBudget caps the rows one pass touches across all rules, so a huge
	// backlog is repaired over several passes instead of one unbounded one.
	PassBudget int
}

// Worker roles: the loops a cmd/worker process runs (WORKER_ROLES). A channel
// role ("push", "email", "sms") runs that channel's pools. Deployments split
// roles across processes to scale them independently; "all" runs every one.
const (
	RoleMover   = "mover"
	RoleSweeper = "sweeper"
)

// Roles returns every valid role, channel roles first.
func Roles() []string {
	out := make([]string, 0, 5)
	for _, ch := range domain.DeliverableChannels() {
		out = append(out, string(ch))
	}
	return append(out, RoleMover, RoleSweeper)
}

// PoolKey names one worker pool: there is one per channel and priority, each
// reading its own stream, so a bulk backlog can't starve high priority.
type PoolKey struct {
	Channel  domain.Channel
	Priority domain.Priority
}

// String returns e.g. "email:high", the form used in logs and metrics.
func (k PoolKey) String() string { return string(k.Channel) + ":" + string(k.Priority) }

// WorkerConfig configures cmd/worker.
type WorkerConfig struct {
	Roles map[string]bool
	// Pools holds each pool's sender concurrency; 0 means the pool is not
	// started in this process.
	Pools map[PoolKey]int
	// ClaimBatch is the most stream entries read, and rows claimed, at once.
	ClaimBatch int
	// Lease is how long a claim holds a row. It must outlast SendTimeout with
	// room for the outcome write, or a slow send is sent twice (A1 fences the
	// second outcome, but the duplicate has already gone out).
	Lease time.Duration
	// ClaimSkew lets a claim take a row due this much in the future, so an
	// entry the mover released on a slightly fast clock isn't bounced (A11).
	ClaimSkew time.Duration
	// SendTimeout bounds one provider call.
	SendTimeout time.Duration
	// ResultFlush is how long the writer waits to batch outcomes, per
	// priority: 0 writes each outcome at once (high), more trades latency for
	// fewer, larger transactions (bulk).
	ResultFlush map[domain.Priority]time.Duration
	// ReclaimEvery and ReclaimIdle drive XAUTOCLAIM: entries delivered to a
	// consumer that died, idle longer than ReclaimIdle, are taken over.
	ReclaimEvery time.Duration
	ReclaimIdle  time.Duration
	// MoverInterval and MoverBatch drive the delayed-set mover.
	MoverInterval time.Duration
	MoverBatch    int
	// SinkURL is the local provider simulator (cmd/sink) every channel sends
	// to until the real providers are wired.
	SinkURL string
}

// Has reports whether the process runs role.
func (w WorkerConfig) Has(role string) bool { return w.Roles[role] }

// Load reads the configuration through getenv (os.Getenv in main; a map lookup
// in tests) and validates it. The error lists every problem found.
func Load(getenv func(string) string) (Config, error) {
	r := &reader{get: getenv}
	c := Config{
		HTTPAddr:           r.str("HTTP_ADDR", ":8080"),
		PublicURL:          r.str("PUBLIC_URL", "http://localhost:8080"),
		MetricsAddr:        r.str("METRICS_ADDR", ":9090"),
		LogFormat:          r.str("LOG_FORMAT", logging.FormatJSON),
		ShutdownDrain:      r.dur("SHUTDOWN_DRAIN", 5*time.Second),
		RequestTimeout:     r.dur("REQUEST_TIMEOUT", 5*time.Second),
		PhoneDefaultRegion: r.str("PHONE_DEFAULT_REGION", "IN"),
		PG: PGConfig{
			URL:              r.requiredSecret("DATABASE_URL"),
			MaxConns:         int32(r.int("PG_MAX_CONNS", 15)), //nolint:gosec // range-checked in validate
			StatementTimeout: r.dur("PG_STATEMENT_TIMEOUT", 5*time.Second),
		},
		Redis: RedisConfig{
			URL:      Secret(r.str("REDIS_URL", "redis://localhost:6379/0")),
			PoolSize: r.int("REDIS_POOL_SIZE", 20),
		},
		Retry: RetryConfig{
			MaxAttempts: map[domain.Channel]int{
				domain.ChannelPush:  r.int("MAX_ATTEMPTS_PUSH", 5),
				domain.ChannelEmail: r.int("MAX_ATTEMPTS_EMAIL", 8),
				domain.ChannelSMS:   r.int("MAX_ATTEMPTS_SMS", 4),
			},
			Base: r.dur("RETRY_BASE", 2*time.Second),
			Cap:  r.dur("RETRY_CAP", 10*time.Minute),
		},
		Sweep: SweepConfig{
			Horizon:      r.dur("SCHEDULE_HORIZON", time.Hour),
			Interval:     r.dur("SWEEP_INTERVAL", 30*time.Second),
			EnqueueGrace: r.dur("SWEEP_ENQUEUE_GRACE", 30*time.Second),
			StaleAfter:   r.dur("SWEEP_STALE_AFTER", 15*time.Minute),
			Batch:        r.int("SWEEP_BATCH", 5000),
			PassBudget:   r.int("SWEEP_PASS_BUDGET", 50000),
		},
		Worker: WorkerConfig{
			Roles:       r.roles("WORKER_ROLES"),
			Pools:       r.pools(),
			ClaimBatch:  r.int("CLAIM_BATCH", 50),
			Lease:       r.dur("LEASE", 60*time.Second),
			ClaimSkew:   r.dur("CLAIM_SKEW", 2*time.Second),
			SendTimeout: r.dur("SEND_TIMEOUT", 10*time.Second),
			ResultFlush: map[domain.Priority]time.Duration{
				domain.PriorityHigh: r.ms("RESULT_FLUSH_MS_HIGH", 0),
				domain.PriorityBulk: r.ms("RESULT_FLUSH_MS_BULK", 100*time.Millisecond),
			},
			ReclaimEvery:  r.dur("RECLAIM_EVERY", 15*time.Second),
			ReclaimIdle:   r.dur("RECLAIM_IDLE", 60*time.Second),
			MoverInterval: r.dur("MOVER_INTERVAL", 250*time.Millisecond),
			MoverBatch:    r.int("MOVER_BATCH", 500),
			SinkURL:       r.str("SINK_URL", "http://localhost:8090"),
		},
		AdminBootstrapKey: r.secret("ADMIN_BOOTSTRAP_KEY"),
	}
	if err := c.LogLevel.UnmarshalText([]byte(r.str("LOG_LEVEL", "info"))); err != nil {
		r.fail("LOG_LEVEL", "want debug, info, warn or error: %v", err)
	}
	r.errs = append(r.errs, c.validate()...)
	if err := r.err(); err != nil {
		return Config{}, fmt.Errorf("invalid configuration:\n%w", err)
	}
	return c, nil
}

// validate checks rules that span fields or need parsing beyond the type.
func (c Config) validate() []error {
	var errs []error
	bad := func(key, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: "+format, append([]any{key}, args...)...))
	}

	for key, addr := range map[string]string{"HTTP_ADDR": c.HTTPAddr, "METRICS_ADDR": c.MetricsAddr} {
		if _, _, err := net.SplitHostPort(addr); err != nil {
			bad(key, "want host:port or :port, got %q", addr)
		}
	}
	if u, err := url.Parse(c.PublicURL); err != nil || !u.IsAbs() || u.Host == "" {
		bad("PUBLIC_URL", "must be an absolute URL, got %q", c.PublicURL)
	}
	if c.LogFormat != logging.FormatJSON && c.LogFormat != logging.FormatText {
		bad("LOG_FORMAT", "want json or text, got %q", c.LogFormat)
	}
	if c.ShutdownDrain < 0 {
		bad("SHUTDOWN_DRAIN", "must not be negative")
	}
	if c.RequestTimeout <= 0 {
		bad("REQUEST_TIMEOUT", "must be positive")
	}
	if len(c.PhoneDefaultRegion) != 2 {
		bad("PHONE_DEFAULT_REGION", "want an ISO 3166-1 alpha-2 code like IN, got %q", c.PhoneDefaultRegion)
	}
	if c.PG.MaxConns < 1 || c.PG.MaxConns > 1000 {
		bad("PG_MAX_CONNS", "want 1–1000, got %d", c.PG.MaxConns)
	}
	if c.PG.StatementTimeout < 0 {
		bad("PG_STATEMENT_TIMEOUT", "must not be negative")
	}
	if c.Redis.PoolSize < 0 {
		bad("REDIS_POOL_SIZE", "must not be negative")
	}
	for _, ch := range domain.DeliverableChannels() {
		if n := c.Retry.MaxAttempts[ch]; n < 1 || n > 50 {
			bad("MAX_ATTEMPTS_"+strings.ToUpper(string(ch)), "want 1–50, got %d", n)
		}
	}
	if c.Retry.Base <= 0 {
		bad("RETRY_BASE", "must be positive")
	}
	if c.Retry.Cap < c.Retry.Base {
		bad("RETRY_CAP", "must be at least RETRY_BASE (%v), got %v", c.Retry.Base, c.Retry.Cap)
	}
	errs = append(errs, c.Sweep.validate()...)
	errs = append(errs, c.Worker.validate()...)
	for key, s := range map[string]Secret{"DATABASE_URL": c.PG.URL, "REDIS_URL": c.Redis.URL} {
		if s == "" {
			continue // a missing required value is already reported
		}
		// Don't echo the URL: it can contain a password.
		if u, err := url.Parse(s.Reveal()); err != nil || u.Scheme == "" {
			bad(key, "not a valid URL")
		}
	}
	return errs
}

func (s SweepConfig) validate() []error {
	var errs []error
	bad := func(key, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: "+format, append([]any{key}, args...)...))
	}
	for key, d := range map[string]time.Duration{
		"SCHEDULE_HORIZON": s.Horizon, "SWEEP_INTERVAL": s.Interval, "SWEEP_ENQUEUE_GRACE": s.EnqueueGrace,
	} {
		if d <= 0 {
			bad(key, "must be positive")
		}
	}
	// R5 must not fire on entries a healthy pass would still reach.
	if s.StaleAfter < 2*s.Interval {
		bad("SWEEP_STALE_AFTER", "must be at least twice SWEEP_INTERVAL (%v), got %v", s.Interval, s.StaleAfter)
	}
	if s.Batch < 1 || s.Batch > 50_000 {
		bad("SWEEP_BATCH", "want 1–50000, got %d", s.Batch)
	}
	if s.PassBudget < s.Batch {
		bad("SWEEP_PASS_BUDGET", "must be at least SWEEP_BATCH (%d), got %d", s.Batch, s.PassBudget)
	}
	return errs
}

func (w WorkerConfig) validate() []error {
	var errs []error
	bad := func(key, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: "+format, append([]any{key}, args...)...))
	}
	for k, n := range w.Pools {
		if n < 0 || n > 4096 {
			bad(poolEnv(k), "want 0–4096, got %d", n)
		}
	}
	if w.ClaimBatch < 1 || w.ClaimBatch > 1000 {
		bad("CLAIM_BATCH", "want 1–1000, got %d", w.ClaimBatch)
	}
	if w.SendTimeout <= 0 {
		bad("SEND_TIMEOUT", "must be positive")
	}
	if w.Lease <= 2*w.SendTimeout {
		bad("LEASE", "must exceed twice SEND_TIMEOUT (%v), got %v", w.SendTimeout, w.Lease)
	}
	if w.ClaimSkew < 0 || w.ClaimSkew > time.Minute {
		bad("CLAIM_SKEW", "want 0–1m, got %v", w.ClaimSkew)
	}
	for p, key := range map[domain.Priority]string{
		domain.PriorityHigh: "RESULT_FLUSH_MS_HIGH", domain.PriorityBulk: "RESULT_FLUSH_MS_BULK",
	} {
		if d := w.ResultFlush[p]; d < 0 || d > 5*time.Second {
			bad(key, "want 0–5000, got %d", d.Milliseconds())
		}
	}
	if w.ReclaimEvery <= 0 {
		bad("RECLAIM_EVERY", "must be positive")
	}
	// An entry idle for less than a send could still be in a live worker's hands.
	if w.ReclaimIdle <= w.SendTimeout {
		bad("RECLAIM_IDLE", "must exceed SEND_TIMEOUT (%v), got %v", w.SendTimeout, w.ReclaimIdle)
	}
	if w.MoverInterval <= 0 {
		bad("MOVER_INTERVAL", "must be positive")
	}
	if w.MoverBatch < 1 || w.MoverBatch > 10_000 {
		bad("MOVER_BATCH", "want 1–10000, got %d", w.MoverBatch)
	}
	if u, err := url.Parse(w.SinkURL); err != nil || !u.IsAbs() || u.Host == "" {
		bad("SINK_URL", "must be an absolute URL, got %q", w.SinkURL)
	}
	return errs
}

// defaultPools are the sender concurrencies per pool (PLAN §17). Bulk pools are
// larger: their backlog is deeper, and their latency matters less.
var defaultPools = map[PoolKey]int{
	{domain.ChannelPush, domain.PriorityHigh}:  16,
	{domain.ChannelPush, domain.PriorityBulk}:  64,
	{domain.ChannelEmail, domain.PriorityHigh}: 8,
	{domain.ChannelEmail, domain.PriorityBulk}: 32,
	{domain.ChannelSMS, domain.PriorityHigh}:   8,
	{domain.ChannelSMS, domain.PriorityBulk}:   16,
}

// poolEnv returns the variable that sizes pool k, e.g. POOL_EMAIL_HIGH.
func poolEnv(k PoolKey) string {
	return "POOL_" + strings.ToUpper(string(k.Channel)) + "_" + strings.ToUpper(string(k.Priority))
}

func (r *reader) pools() map[PoolKey]int {
	out := make(map[PoolKey]int, len(defaultPools))
	for k, def := range defaultPools {
		out[k] = r.int(poolEnv(k), def)
	}
	return out
}

// roles parses a comma-separated role list; empty or "all" means every role.
func (r *reader) roles(key string) map[string]bool {
	valid := Roles()
	out := make(map[string]bool, len(valid))
	list := r.list(key)
	if len(list) == 0 || (len(list) == 1 && list[0] == "all") {
		for _, role := range valid {
			out[role] = true
		}
		return out
	}
	for _, role := range list {
		if !slices.Contains(valid, role) {
			r.fail(key, "unknown role %q (want all, or some of %s)", role, strings.Join(valid, ", "))
			continue
		}
		out[role] = true
	}
	return out
}
