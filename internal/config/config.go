// Package config reads the process environment once, at start-up, into typed and
// validated structs. No other package reads environment variables.
//
// "Parse, don't validate": after Load returns, the rest of the program can't see
// an invalid configuration.
//
// Sections for later components (worker pools, retry, fan-out, tracking, FCM,
// SMTP, SMS, breaker) are added with the code that reads them.
package config

import (
	"fmt"
	"log/slog"
	"net"
	"net/url"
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

	PG    PGConfig
	Redis RedisConfig
	Retry RetryConfig
	Sweep SweepConfig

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
// each delivery row when it's planned; the worker (Day 4) adds the backoff.
type RetryConfig struct {
	MaxAttempts map[domain.Channel]int
}

// SweepConfig configures the repair sweeper. The send path uses Horizon too: a
// send_at beyond it is stored SCHEDULED, with nothing in Redis, and the
// sweeper promotes it when it comes within the horizon.
type SweepConfig struct {
	Horizon time.Duration
}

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
		Retry: RetryConfig{MaxAttempts: map[domain.Channel]int{
			domain.ChannelPush:  r.int("MAX_ATTEMPTS_PUSH", 5),
			domain.ChannelEmail: r.int("MAX_ATTEMPTS_EMAIL", 8),
			domain.ChannelSMS:   r.int("MAX_ATTEMPTS_SMS", 4),
		}},
		Sweep: SweepConfig{
			Horizon: r.dur("SCHEDULE_HORIZON", time.Hour),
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
	if c.Sweep.Horizon <= 0 {
		bad("SCHEDULE_HORIZON", "must be positive")
	}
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
