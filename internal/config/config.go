// Package config reads the process environment once, at start-up, into typed and
// validated structs. No other package reads environment variables.
//
// "Parse, don't validate": after Load returns, the rest of the program can't see
// an invalid configuration.
//
// Each section is added with the code that reads it.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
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
	// PriorityIsolation keeps high-priority deliveries on their own streams
	// (the default). Off, they share the bulk streams: the runbook's
	// isolation experiment, never a production setting.
	PriorityIsolation bool
	// PprofEnabled serves net/http/pprof on the worker's METRICS_ADDR, for
	// the tuning runs.
	PprofEnabled bool

	PG        PGConfig
	Redis     RedisConfig
	Retry     RetryConfig
	Sweep     SweepConfig
	Worker    WorkerConfig
	Tracking  TrackingConfig
	SMTP      SMTPConfig
	FCM       FCMConfig
	Demo      DemoConfig
	SMS       SMSConfig
	Breaker   BreakerConfig
	Receipts  ReceiptsConfig
	Retention RetentionConfig
	Fanout    FanoutConfig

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
	// RoleReconciler applies receipts parked before their delivery caught up
	// (A22).
	RoleReconciler = "reconciler"
	// RoleFanout runs the broadcast planner, chunk workers and finaliser.
	RoleFanout = "fanout"
)

// Roles returns every valid role, channel roles first.
func Roles() []string {
	out := make([]string, 0, 7)
	for _, ch := range domain.DeliverableChannels() {
		out = append(out, string(ch))
	}
	return append(out, RoleMover, RoleSweeper, RoleReconciler, RoleFanout)
}

// FanoutConfig configures broadcasts (PLAN §9).
type FanoutConfig struct {
	// Chunk is the most users in one chunk.
	Chunk int
	// PlanPoll is how often the planner looks for due broadcasts.
	PlanPoll time.Duration
	// Workers is how many chunks one process expands at once.
	Workers int
	// HighWatermark and LowWatermark (entries summed over the bulk streams):
	// chunk workers pause at the first and resume at the second.
	HighWatermark int64
	LowWatermark  int64
	// FinaliseEvery is the finaliser's interval; CancelBatch the deliveries it
	// cancels per statement.
	FinaliseEvery time.Duration
	CancelBatch   int
	// ChunkGrace is how old an unfinished chunk must be before the sweeper
	// repairs it (R6, R7); ChunkRequeue how long before R6 rewrites the entry
	// of a chunk that still hasn't run.
	ChunkGrace   time.Duration
	ChunkRequeue time.Duration
}

// PoolKey names one worker pool: there is one per channel and priority, each
// reading its own stream, so a bulk backlog can't starve high priority.
type PoolKey struct {
	Channel  domain.Channel
	Priority domain.Priority
}

// String returns e.g. "email:high", the form used in logs and metrics.
func (k PoolKey) String() string { return string(k.Channel) + ":" + string(k.Priority) }

// MarshalText is String. encoding/json needs it to encode a map keyed by
// PoolKey: without it, logging or marshalling a Config fails.
func (k PoolKey) MarshalText() ([]byte, error) { return []byte(k.String()), nil }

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
	// SinkURL is the local provider simulator's generic endpoint (cmd/sink),
	// the "sink" SMS provider (SMS_PRIMARY=sink for pipeline benchmarks).
	SinkURL string
}

// Has reports whether the process runs role.
func (w WorkerConfig) Has(role string) bool { return w.Roles[role] }

// TrackingConfig holds the keys that sign tracking, click and unsubscribe
// tokens (A16). The API and the worker must share them. It is parsed when set
// and validated by Require, which only the processes that sign or verify call,
// so cmd/migrate runs without it.
type TrackingConfig struct {
	// Keys maps a key ID (1–255) to its 32 raw bytes.
	Keys map[byte]Secret
	// ActiveKID signs new tokens; every key in Keys verifies.
	ActiveKID byte
}

// Require reports an error unless tracking keys are configured.
func (t TrackingConfig) Require() error {
	if len(t.Keys) == 0 {
		return errors.New("TRACKING_KEYS: required (generate one with `make tracking-key`)")
	}
	return nil
}

// KeyBytes returns the keys as tracking.NewSigner takes them.
func (t TrackingConfig) KeyBytes() map[byte][]byte {
	out := make(map[byte][]byte, len(t.Keys))
	for kid, k := range t.Keys {
		out[kid] = []byte(k.Reveal())
	}
	return out
}

// SMTP TLS policies.
const (
	SMTPTLSNone          = "none"
	SMTPTLSOpportunistic = "opportunistic"
	SMTPTLSMandatory     = "mandatory"
)

// SMTPConfig configures the email channel's connection pool (PLAN §11.2).
type SMTPConfig struct {
	Host string
	Port int
	User string
	Pass Secret
	From string
	// TLS is none, opportunistic (STARTTLS when offered; the default, which
	// works with Mailpit and real relays alike) or mandatory.
	TLS string
	// PoolSize bounds open connections; MaxPerConn reconnects after that
	// many messages, under relays' per-session caps.
	PoolSize   int
	MaxPerConn int
	// IdleCheck is how long a connection may sit unused before it is probed
	// (RSET) before reuse.
	IdleCheck time.Duration
	// MsgIDDomain is the right-hand side of Message-ID: <delivery_id@domain>,
	// the provider message ID bounces are matched on.
	MsgIDDomain string
}

// FCMGoogleEndpoint is Firebase Cloud Messaging's real endpoint.
const FCMGoogleEndpoint = "https://fcm.googleapis.com"

// FCMConfig configures the push channel (PLAN §11.1).
type FCMConfig struct {
	// Endpoint is FCMGoogleEndpoint, or the sink's FCM fake (the default, so
	// local runs need no Firebase project).
	Endpoint string
	// ProjectID defaults to the service account's project.
	ProjectID string
	// CredentialsFile is the service-account JSON key. Required with Google's
	// endpoint; ignored by the sink.
	CredentialsFile string
	// Concurrency bounds the parallel FCM calls for one delivery's devices.
	Concurrency int
}

// DemoConfig configures the web push demo page (/demo).
type DemoConfig struct {
	Enabled bool
	// APIKey is the demo-scoped key the page uses to register devices. It is
	// public by design; cmd/migrate creates its client.
	APIKey   Secret
	Firebase FirebaseWebConfig
}

// FirebaseWebConfig is the Firebase web app config and VAPID public key.
// None of it is secret: it ships to every browser that opens the page.
type FirebaseWebConfig struct {
	APIKey            string
	ProjectID         string
	MessagingSenderID string
	AppID             string
	VAPIDKey          string
}

// SMS providers (SMS_PRIMARY, SMS_SECONDARY).
const (
	SMSMSG91  = "msg91"
	SMSTwilio = "twilio"
	SMSSink   = "sink"
)

// ProviderNames are the provider names senders report, and so the names the
// chaos switch (/admin/chaos) accepts: FCM, SMTP, then the SMS providers.
// TestProviderNames (cmd/worker) checks them against the senders.
func ProviderNames() []string {
	return []string{"fcm", "smtp", SMSMSG91, SMSTwilio, SMSSink}
}

// SMSConfig configures the SMS channel (PLAN §11.3): a primary provider and an
// optional secondary it fails over to within one attempt. MSG91 and Twilio
// point at the sink by default; nothing here sends a real SMS unless a base
// URL is changed.
type SMSConfig struct {
	Primary   string
	Secondary string // "": no failover (SMS_SECONDARY=none)
	MSG91     MSG91Config
	Twilio    TwilioConfig
}

// MSG91Config configures MSG91's Flow API.
type MSG91Config struct {
	BaseURL string
	AuthKey Secret
	// WebhookSecret is the path segment of the DLR webhook
	// (/webhooks/msg91/{secret}): MSG91 doesn't sign its callbacks.
	WebhookSecret Secret
	// RPS is this replica's share of the account's rate limit.
	RPS float64
}

// TwilioConfig configures Twilio's Messages API.
type TwilioConfig struct {
	BaseURL    string
	AccountSID string
	// AuthToken authenticates our requests and verifies Twilio's callback
	// signatures, so the API needs it too. No default: a known token would
	// let anyone forge callbacks, so the API serves the webhook only when
	// it is set. The sink accepts any token.
	AuthToken Secret
	From      string
	RPS       float64
}

// BreakerConfig configures every provider's circuit breaker (PLAN §24.5). A
// breaker opens after Consecutive retryable failures in a row, or when at
// least MinRequests calls in the last Window failed at FailRatio or more; it
// lets one probe through after OpenFor.
type BreakerConfig struct {
	Window      time.Duration
	MinRequests int
	FailRatio   float64
	Consecutive int
	OpenFor     time.Duration
}

// ReceiptsConfig configures the reconciler, which applies receipts parked
// before their delivery caught up (A22).
type ReceiptsConfig struct {
	ReconcileEvery time.Duration
	ReconcileBatch int
	// MaxAge drops a parked receipt that still matches nothing: a DLR for a
	// message we never recorded as sent.
	MaxAge time.Duration
}

// RetentionConfig bounds the event log and the idempotency data (PLAN §6).
// The job runs once a day, in the process with the sweeper role.
type RetentionConfig struct {
	Events   time.Duration // delivery_events
	Receipts time.Duration // pending_receipts (a backstop for the reconciler)
	// Responses is the idempotency window: after it a replay of the same
	// request is 409 idempotency_window_expired instead of the stored body.
	Responses time.Duration
	Batch     int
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
		PriorityIsolation:  r.bool("PRIORITY_ISOLATION", true),
		PprofEnabled:       r.bool("PPROF_ENABLED", false),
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
		Tracking: r.tracking(),
		SMTP: SMTPConfig{
			Host:        r.str("SMTP_HOST", "localhost"),
			Port:        r.int("SMTP_PORT", 1025),
			User:        r.str("SMTP_USER", ""),
			Pass:        r.secret("SMTP_PASS"),
			From:        r.str("SMTP_FROM", "Notify <no-reply@notify.local>"),
			TLS:         r.str("SMTP_TLS", SMTPTLSOpportunistic),
			PoolSize:    r.int("SMTP_POOL_SIZE", 8),
			MaxPerConn:  r.int("SMTP_MAX_PER_CONN", 100),
			IdleCheck:   r.dur("SMTP_IDLE_CHECK", 30*time.Second),
			MsgIDDomain: r.str("SMTP_MSGID_DOMAIN", "notify.local"),
		},
		FCM: FCMConfig{
			Endpoint:        r.str("FCM_ENDPOINT", "http://localhost:8090"),
			ProjectID:       r.str("FCM_PROJECT_ID", ""),
			CredentialsFile: r.str("FCM_CREDENTIALS_FILE", ""),
			Concurrency:     r.int("FCM_CONCURRENCY", 4),
		},
		Demo: DemoConfig{
			Enabled: r.bool("DEMO_ENABLED", false),
			APIKey:  r.secret("DEMO_API_KEY"),
			Firebase: FirebaseWebConfig{
				APIKey:            r.str("FIREBASE_API_KEY", ""),
				ProjectID:         r.str("FIREBASE_PROJECT_ID", r.str("FCM_PROJECT_ID", "")),
				MessagingSenderID: r.str("FIREBASE_MESSAGING_SENDER_ID", ""),
				AppID:             r.str("FIREBASE_APP_ID", ""),
				VAPIDKey:          r.str("FIREBASE_VAPID_KEY", ""),
			},
		},
		SMS: SMSConfig{
			Primary:   r.str("SMS_PRIMARY", SMSMSG91),
			Secondary: r.str("SMS_SECONDARY", SMSTwilio),
			MSG91: MSG91Config{
				BaseURL:       r.str("MSG91_BASE_URL", "http://localhost:8090"),
				AuthKey:       Secret(r.str("MSG91_AUTH_KEY", "sink")),
				WebhookSecret: r.secret("MSG91_WEBHOOK_SECRET"),
				RPS:           r.float("MSG91_RPS", 50),
			},
			Twilio: TwilioConfig{
				BaseURL:    r.str("TWILIO_BASE_URL", "http://localhost:8090"),
				AccountSID: r.str("TWILIO_ACCOUNT_SID", "ACsink"),
				AuthToken:  r.secret("TWILIO_AUTH_TOKEN"),
				From:       r.str("TWILIO_FROM", "+15005550006"),
				RPS:        r.float("TWILIO_RPS", 50),
			},
		},
		Breaker: BreakerConfig{
			Window:      r.dur("BREAKER_WINDOW", 30*time.Second),
			MinRequests: r.int("BREAKER_MIN_REQUESTS", 20),
			FailRatio:   r.float("BREAKER_FAIL_RATIO", 0.5),
			Consecutive: r.int("BREAKER_CONSECUTIVE", 5),
			OpenFor:     r.dur("BREAKER_OPEN_FOR", 30*time.Second),
		},
		Receipts: ReceiptsConfig{
			ReconcileEvery: r.dur("RECONCILE_EVERY", 10*time.Second),
			ReconcileBatch: r.int("RECONCILE_BATCH", 500),
			MaxAge:         r.dur("RECEIPT_MAX_AGE", 10*time.Minute),
		},
		Retention: RetentionConfig{
			Events:    r.dur("RETENTION_EVENTS", 30*24*time.Hour),
			Receipts:  r.dur("RETENTION_RECEIPTS", 7*24*time.Hour),
			Responses: r.dur("RETENTION_RESPONSES", 7*24*time.Hour),
			Batch:     r.int("RETENTION_BATCH", 10_000),
		},
		Fanout: FanoutConfig{
			Chunk:         r.int("FANOUT_CHUNK", 1000),
			PlanPoll:      r.dur("FANOUT_PLAN_POLL", time.Second),
			Workers:       r.int("FANOUT_WORKERS", 4),
			HighWatermark: int64(r.int("FANOUT_HIGH_WATERMARK", 200_000)),
			LowWatermark:  int64(r.int("FANOUT_LOW_WATERMARK", 50_000)),
			FinaliseEvery: r.dur("FANOUT_FINALISE_EVERY", 10*time.Second),
			CancelBatch:   r.int("FANOUT_CANCEL_BATCH", 10_000),
			ChunkGrace:    r.dur("FANOUT_CHUNK_GRACE", 30*time.Second),
			ChunkRequeue:  r.dur("FANOUT_CHUNK_REQUEUE", time.Hour),
		},
		AdminBootstrapKey: r.secret("ADMIN_BOOTSTRAP_KEY"),
	}
	if c.SMS.Secondary == "none" {
		c.SMS.Secondary = ""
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
	errs = append(errs, c.SMTP.validate()...)
	errs = append(errs, c.FCM.validate()...)
	errs = append(errs, c.Demo.validate()...)
	errs = append(errs, c.SMS.validate()...)
	errs = append(errs, c.Breaker.validate()...)
	errs = append(errs, c.Receipts.validate()...)
	errs = append(errs, c.Retention.validate()...)
	errs = append(errs, c.Fanout.validate()...)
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

func (s SMTPConfig) validate() []error {
	var errs []error
	bad := func(key, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: "+format, append([]any{key}, args...)...))
	}
	if s.Host == "" {
		bad("SMTP_HOST", "must not be empty")
	}
	if s.Port < 1 || s.Port > 65535 {
		bad("SMTP_PORT", "want 1–65535, got %d", s.Port)
	}
	if _, err := mail.ParseAddress(s.From); err != nil {
		bad("SMTP_FROM", "not an address: %q", s.From)
	}
	if !slices.Contains([]string{SMTPTLSNone, SMTPTLSOpportunistic, SMTPTLSMandatory}, s.TLS) {
		bad("SMTP_TLS", "want none, opportunistic or mandatory, got %q", s.TLS)
	}
	if s.PoolSize < 1 || s.PoolSize > 256 {
		bad("SMTP_POOL_SIZE", "want 1–256, got %d", s.PoolSize)
	}
	if s.MaxPerConn < 1 {
		bad("SMTP_MAX_PER_CONN", "must be positive")
	}
	if s.IdleCheck <= 0 {
		bad("SMTP_IDLE_CHECK", "must be positive")
	}
	if s.MsgIDDomain == "" || strings.ContainsAny(s.MsgIDDomain, "<>@ ") {
		bad("SMTP_MSGID_DOMAIN", "want a bare domain, got %q", s.MsgIDDomain)
	}
	return errs
}

func (f FCMConfig) validate() []error {
	var errs []error
	if u, err := url.Parse(f.Endpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, fmt.Errorf("FCM_ENDPOINT: must be an absolute http(s) URL, got %q", f.Endpoint))
	}
	// Without credentials the sender uses a dummy token, which only the sink
	// accepts; against Google it would fail every push at runtime instead.
	if strings.TrimRight(f.Endpoint, "/") == FCMGoogleEndpoint && f.CredentialsFile == "" {
		errs = append(errs, errors.New("FCM_CREDENTIALS_FILE: required with Google's FCM endpoint"))
	}
	if f.Concurrency < 1 || f.Concurrency > 64 {
		errs = append(errs, fmt.Errorf("FCM_CONCURRENCY: want 1–64, got %d", f.Concurrency))
	}
	return errs
}

func (d DemoConfig) validate() []error {
	if !d.Enabled {
		return nil
	}
	var errs []error
	for key, v := range map[string]string{
		"DEMO_API_KEY":                 d.APIKey.Reveal(),
		"FIREBASE_API_KEY":             d.Firebase.APIKey,
		"FIREBASE_PROJECT_ID":          d.Firebase.ProjectID,
		"FIREBASE_MESSAGING_SENDER_ID": d.Firebase.MessagingSenderID,
		"FIREBASE_APP_ID":              d.Firebase.AppID,
		"FIREBASE_VAPID_KEY":           d.Firebase.VAPIDKey,
	} {
		if v == "" {
			errs = append(errs, fmt.Errorf("%s: required when DEMO_ENABLED=true", key))
		}
	}
	slices.SortFunc(errs, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return errs
}

func (s SMSConfig) validate() []error {
	var errs []error
	bad := func(key, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: "+format, append([]any{key}, args...)...))
	}
	providers := []string{SMSMSG91, SMSTwilio, SMSSink}
	if !slices.Contains(providers, s.Primary) {
		bad("SMS_PRIMARY", "want msg91, twilio or sink, got %q", s.Primary)
	}
	if s.Secondary != "" && (!slices.Contains(providers, s.Secondary) || s.Secondary == s.Primary) {
		bad("SMS_SECONDARY", "want msg91, twilio, sink or none, and not SMS_PRIMARY; got %q", s.Secondary)
	}
	for key, u := range map[string]string{"MSG91_BASE_URL": s.MSG91.BaseURL, "TWILIO_BASE_URL": s.Twilio.BaseURL} {
		if p, err := url.Parse(u); err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
			bad(key, "must be an absolute http(s) URL, got %q", u)
		}
	}
	for key, rps := range map[string]float64{"MSG91_RPS": s.MSG91.RPS, "TWILIO_RPS": s.Twilio.RPS} {
		if rps <= 0 || rps > 10_000 {
			bad(key, "want 0–10000 (exclusive of 0), got %v", rps)
		}
	}
	if !strings.HasPrefix(s.Twilio.From, "+") {
		bad("TWILIO_FROM", "want an E.164 number, got %q", s.Twilio.From)
	}
	slices.SortFunc(errs, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return errs
}

func (b BreakerConfig) validate() []error {
	var errs []error
	bad := func(key, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: "+format, append([]any{key}, args...)...))
	}
	// The window is a ring of one-second buckets.
	if b.Window < time.Second || b.Window > 10*time.Minute {
		bad("BREAKER_WINDOW", "want 1s–10m, got %v", b.Window)
	}
	if b.MinRequests < 1 {
		bad("BREAKER_MIN_REQUESTS", "must be positive")
	}
	if b.FailRatio <= 0 || b.FailRatio > 1 {
		bad("BREAKER_FAIL_RATIO", "want (0, 1], got %v", b.FailRatio)
	}
	if b.Consecutive < 1 {
		bad("BREAKER_CONSECUTIVE", "must be positive")
	}
	if b.OpenFor <= 0 {
		bad("BREAKER_OPEN_FOR", "must be positive")
	}
	return errs
}

func (r ReceiptsConfig) validate() []error {
	var errs []error
	if r.ReconcileEvery <= 0 {
		errs = append(errs, errors.New("RECONCILE_EVERY: must be positive"))
	}
	if r.ReconcileBatch < 1 || r.ReconcileBatch > 10_000 {
		errs = append(errs, fmt.Errorf("RECONCILE_BATCH: want 1–10000, got %d", r.ReconcileBatch))
	}
	if r.MaxAge < 2*r.ReconcileEvery {
		errs = append(errs, fmt.Errorf("RECEIPT_MAX_AGE: must be at least twice RECONCILE_EVERY (%v), got %v", r.ReconcileEvery, r.MaxAge))
	}
	return errs
}

func (r RetentionConfig) validate() []error {
	var errs []error
	// A day at least: a client retrying a send for hours must still get its
	// stored response, and events back the timeline users ask about.
	for key, d := range map[string]time.Duration{
		"RETENTION_EVENTS": r.Events, "RETENTION_RECEIPTS": r.Receipts, "RETENTION_RESPONSES": r.Responses,
	} {
		if d < 24*time.Hour {
			errs = append(errs, fmt.Errorf("%s: want at least 24h, got %v", key, d))
		}
	}
	if r.Batch < 1 || r.Batch > 100_000 {
		errs = append(errs, fmt.Errorf("RETENTION_BATCH: want 1–100000, got %d", r.Batch))
	}
	slices.SortFunc(errs, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return errs
}

func (f FanoutConfig) validate() []error {
	var errs []error
	bad := func(key, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: "+format, append([]any{key}, args...)...))
	}
	if f.Chunk < 1 || f.Chunk > 10_000 {
		bad("FANOUT_CHUNK", "want 1–10000, got %d", f.Chunk)
	}
	if f.Workers < 1 || f.Workers > 64 {
		bad("FANOUT_WORKERS", "want 1–64, got %d", f.Workers)
	}
	if f.HighWatermark < 1 {
		bad("FANOUT_HIGH_WATERMARK", "must be positive")
	}
	if f.LowWatermark < 0 || f.LowWatermark >= f.HighWatermark {
		bad("FANOUT_LOW_WATERMARK", "want 0 or more, below FANOUT_HIGH_WATERMARK (%d), got %d", f.HighWatermark, f.LowWatermark)
	}
	if f.CancelBatch < 1 || f.CancelBatch > 100_000 {
		bad("FANOUT_CANCEL_BATCH", "want 1–100000, got %d", f.CancelBatch)
	}
	for key, d := range map[string]time.Duration{
		"FANOUT_PLAN_POLL": f.PlanPoll, "FANOUT_FINALISE_EVERY": f.FinaliseEvery, "FANOUT_CHUNK_GRACE": f.ChunkGrace,
	} {
		if d <= 0 {
			bad(key, "must be positive")
		}
	}
	if f.ChunkRequeue < 2*f.ChunkGrace {
		bad("FANOUT_CHUNK_REQUEUE", "must be at least twice FANOUT_CHUNK_GRACE (%v), got %v", f.ChunkGrace, f.ChunkRequeue)
	}
	slices.SortFunc(errs, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return errs
}

// tracking parses TRACKING_KEYS ("1:<base64 32 bytes>,2:<…>") and
// TRACKING_ACTIVE_KID (default: the only key, or required with several).
// The key values never appear in an error.
func (r *reader) tracking() TrackingConfig {
	const key = "TRACKING_KEYS"
	t := TrackingConfig{Keys: map[byte]Secret{}}
	for _, item := range strings.Split(strings.TrimSpace(r.get(key)), ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		kidStr, b64, ok := strings.Cut(item, ":")
		kid, err := strconv.Atoi(strings.TrimSpace(kidStr))
		if !ok || err != nil || kid < 1 || kid > 255 {
			r.fail(key, "each item must be <kid 1–255>:<base64 key>")
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
		if err != nil || len(raw) != 32 {
			r.fail(key, "key %d must be 32 bytes, base64-encoded", kid)
			continue
		}
		k := byte(kid) //nolint:gosec // 1–255, checked above
		if _, dup := t.Keys[k]; dup {
			r.fail(key, "key %d appears twice", kid)
		}
		t.Keys[k] = Secret(raw)
	}
	if len(t.Keys) == 0 {
		return TrackingConfig{}
	}
	active := r.int("TRACKING_ACTIVE_KID", 0)
	if active == 0 && len(t.Keys) == 1 {
		for kid := range t.Keys {
			active = int(kid)
		}
	}
	const activeErr = "must name one of the keys in TRACKING_KEYS (required when there are several)"
	if active < 1 || active > 255 {
		r.fail("TRACKING_ACTIVE_KID", activeErr)
		return t
	}
	kid := byte(active) //nolint:gosec // 1–255, checked above
	if _, ok := t.Keys[kid]; !ok {
		r.fail("TRACKING_ACTIVE_KID", activeErr)
		return t
	}
	t.ActiveKID = kid
	return t
}
