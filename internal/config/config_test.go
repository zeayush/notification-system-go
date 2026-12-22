package config_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/zeayush/notification-system-go/internal/config"
	"github.com/zeayush/notification-system-go/internal/domain"
)

const dbURL = "postgres://notify:s3cret-pw@localhost:5432/notify?sslmode=disable"

func env(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func minimal() map[string]string {
	return map[string]string{"DATABASE_URL": dbURL}
}

func TestLoad_DefaultsWithOnlyRequiredVars(t *testing.T) {
	t.Parallel()
	c, err := config.Load(env(minimal()))
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":8080" || c.ShutdownDrain != 5*time.Second || c.PG.MaxConns != 15 ||
		c.LogLevel != slog.LevelInfo || c.PhoneDefaultRegion != "IN" {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if got := c.PG.Pool("notify-api"); got.URL != dbURL || got.AppName != "notify-api" {
		t.Fatalf("Pool() = %+v", got)
	}
	if m := c.Retry.MaxAttempts; m[domain.ChannelPush] != 5 || m[domain.ChannelEmail] != 8 || m[domain.ChannelSMS] != 4 {
		t.Errorf("max attempts = %v, want push 5, email 8, sms 4", m)
	}
	if c.Sweep.Horizon != time.Hour {
		t.Errorf("horizon = %v, want 1h", c.Sweep.Horizon)
	}
}

func TestLoad_DeliveryLimits(t *testing.T) {
	t.Parallel()
	e := minimal()
	e["MAX_ATTEMPTS_SMS"] = "0"
	e["SCHEDULE_HORIZON"] = "-1m"
	_, err := config.Load(env(e))
	if err == nil {
		t.Fatal("Load() = nil error")
	}
	for _, key := range []string{"MAX_ATTEMPTS_SMS", "SCHEDULE_HORIZON"} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error doesn't mention %s:\n%v", key, err)
		}
	}
}

func TestLoad_ReportsEveryErrorAtOnce(t *testing.T) {
	t.Parallel()
	_, err := config.Load(env(map[string]string{
		"SHUTDOWN_DRAIN": "30", // no unit
		"PG_MAX_CONNS":   "many",
		"LOG_FORMAT":     "xml",
		"LOG_LEVEL":      "loud",
		"PUBLIC_URL":     "/relative",
	}))
	if err == nil {
		t.Fatal("Load() = nil error")
	}
	for _, key := range []string{"DATABASE_URL", "SHUTDOWN_DRAIN", "PG_MAX_CONNS", "LOG_FORMAT", "LOG_LEVEL", "PUBLIC_URL"} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error doesn't mention %s:\n%v", key, err)
		}
	}
}

func TestLoad_DurationWithoutUnitIsAnError(t *testing.T) {
	t.Parallel()
	e := minimal()
	e["PG_STATEMENT_TIMEOUT"] = "30"
	if _, err := config.Load(env(e)); err == nil || !strings.Contains(err.Error(), "PG_STATEMENT_TIMEOUT") {
		t.Fatalf("Load() err = %v; want a PG_STATEMENT_TIMEOUT error", err)
	}
}

func TestLoad_InvalidURLErrorDoesNotEchoThePassword(t *testing.T) {
	t.Parallel()
	_, err := config.Load(env(map[string]string{"DATABASE_URL": "::s3cret-pw"}))
	if err == nil || strings.Contains(err.Error(), "s3cret-pw") {
		t.Fatalf("Load() err = %v; want an error without the secret", err)
	}
}

func TestConfig_NeverPrintsSecrets(t *testing.T) {
	t.Parallel()
	e := minimal()
	e["ADMIN_BOOTSTRAP_KEY"] = "nsk_topsecretkey"
	c, err := config.Load(env(e))
	if err != nil {
		t.Fatal(err)
	}

	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("cfg", "cfg", c, "key", c.AdminBootstrapKey)
	js, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}

	outputs := map[string]string{
		"%v":   fmt.Sprintf("%v", c),
		"%+v":  fmt.Sprintf("%+v", c),
		"%#v":  fmt.Sprintf("%#v", c),
		"%s":   fmt.Sprintf("%s", c.AdminBootstrapKey), //nolint:staticcheck // %s on a Secret is what this test exercises
		"%q":   fmt.Sprintf("%q", c.PG.URL),
		"slog": logged.String(),
		"json": string(js),
	}
	for name, out := range outputs {
		if strings.Contains(out, "s3cret-pw") || strings.Contains(out, "topsecretkey") {
			t.Errorf("%s leaks a secret: %s", name, out)
		}
	}
	if c.AdminBootstrapKey.Reveal() != "nsk_topsecretkey" {
		t.Error("Reveal() lost the value")
	}
}

func TestLoad_WorkerDefaults(t *testing.T) {
	t.Parallel()
	c, err := config.Load(env(minimal()))
	if err != nil {
		t.Fatal(err)
	}
	w := c.Worker
	for _, role := range config.Roles() {
		if !w.Has(role) {
			t.Errorf("default roles lack %q", role)
		}
	}
	email := config.PoolKey{Channel: domain.ChannelEmail, Priority: domain.PriorityHigh}
	if w.Pools[email] != 8 || len(w.Pools) != 6 || email.String() != "email:high" {
		t.Errorf("pools = %v", w.Pools)
	}
	if w.ClaimBatch != 50 || w.Lease != time.Minute || w.SendTimeout != 10*time.Second ||
		w.ResultFlush[domain.PriorityHigh] != 0 || w.ResultFlush[domain.PriorityBulk] != 100*time.Millisecond {
		t.Errorf("worker = %+v", w)
	}
	if c.Retry.Base != 2*time.Second || c.Retry.Cap != 10*time.Minute {
		t.Errorf("retry = %+v", c.Retry)
	}
	if s := c.Sweep; s.Interval != 30*time.Second || s.StaleAfter != 15*time.Minute || s.Batch != 5000 {
		t.Errorf("sweep = %+v", s)
	}
}

func TestLoad_WorkerRolesAndPools(t *testing.T) {
	t.Parallel()
	e := minimal()
	e["WORKER_ROLES"] = " Email, sweeper ,"
	e["POOL_PUSH_BULK"] = "0"
	e["RESULT_FLUSH_MS_BULK"] = "250"
	c, err := config.Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Worker.Has("email") || !c.Worker.Has(config.RoleSweeper) || c.Worker.Has("push") || c.Worker.Has(config.RoleMover) {
		t.Errorf("roles = %v; want email and sweeper", c.Worker.Roles)
	}
	if n := c.Worker.Pools[config.PoolKey{Channel: domain.ChannelPush, Priority: domain.PriorityBulk}]; n != 0 {
		t.Errorf("push:bulk = %d; want 0 (not started)", n)
	}
	if d := c.Worker.ResultFlush[domain.PriorityBulk]; d != 250*time.Millisecond {
		t.Errorf("bulk flush = %v", d)
	}
}

func TestLoad_WorkerInvariants(t *testing.T) {
	t.Parallel()
	e := minimal()
	e["WORKER_ROLES"] = "email,fax"
	e["LEASE"] = "15s" // not > 2 × SEND_TIMEOUT (10s)
	e["RECLAIM_IDLE"] = "5s"
	e["RESULT_FLUSH_MS_HIGH"] = "0.5"
	e["POOL_SMS_HIGH"] = "-1"
	e["RETRY_CAP"] = "1s"
	e["SWEEP_STALE_AFTER"] = "45s"
	e["SINK_URL"] = "localhost"
	_, err := config.Load(env(e))
	if err == nil {
		t.Fatal("Load() = nil error")
	}
	for _, key := range []string{
		"WORKER_ROLES", "LEASE", "RECLAIM_IDLE", "RESULT_FLUSH_MS_HIGH", "POOL_SMS_HIGH",
		"RETRY_CAP", "SWEEP_STALE_AFTER", "SINK_URL",
	} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error doesn't mention %s:\n%v", key, err)
		}
	}
}

// trackingKey is a valid base64 32-byte key whose plaintext marker would show
// in any leak.
var trackingKey = base64.StdEncoding.EncodeToString([]byte("leak-marker-0123456789abcdefghij"))

func TestLoad_TrackingIsOptionalButRequirable(t *testing.T) {
	t.Parallel()
	c, err := config.Load(env(minimal()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Tracking.Require() == nil {
		t.Fatal("Require() = nil without TRACKING_KEYS")
	}

	e := minimal()
	e["TRACKING_KEYS"] = "3:" + trackingKey
	c, err = config.Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if c.Tracking.Require() != nil || c.Tracking.ActiveKID != 3 || len(c.Tracking.KeyBytes()[3]) != 32 {
		t.Fatalf("tracking = active %d, %d keys", c.Tracking.ActiveKID, len(c.Tracking.Keys))
	}
	if out := fmt.Sprintf("%v %+v", c, c.Tracking); strings.Contains(out, "leak-marker") {
		t.Fatalf("tracking key printed: %s", out)
	}
}

func TestLoad_TrackingErrors(t *testing.T) {
	t.Parallel()
	for name, kv := range map[string]map[string]string{
		"short key":           {"TRACKING_KEYS": "1:" + base64.StdEncoding.EncodeToString([]byte("short"))},
		"bad kid":             {"TRACKING_KEYS": "0:" + trackingKey},
		"several, no active":  {"TRACKING_KEYS": "1:" + trackingKey + ",2:" + trackingKey},
		"active not in keys":  {"TRACKING_KEYS": "1:" + trackingKey, "TRACKING_ACTIVE_KID": "2"},
		"not base64 at all":   {"TRACKING_KEYS": "1:%%%"},
		"missing kid":         {"TRACKING_KEYS": trackingKey},
		"duplicate kid":       {"TRACKING_KEYS": "1:" + trackingKey + ",1:" + trackingKey, "TRACKING_ACTIVE_KID": "1"},
		"active out of range": {"TRACKING_KEYS": "1:" + trackingKey, "TRACKING_ACTIVE_KID": "300"},
	} {
		e := minimal()
		for k, v := range kv {
			e[k] = v
		}
		_, err := config.Load(env(e))
		if err == nil {
			t.Errorf("%s: Load() = nil error", name)
			continue
		}
		if strings.Contains(err.Error(), "leak-marker") || strings.Contains(err.Error(), trackingKey) {
			t.Errorf("%s: error echoes the key: %v", name, err)
		}
	}
}

func TestLoad_SMTP(t *testing.T) {
	t.Parallel()
	c, err := config.Load(env(minimal()))
	if err != nil {
		t.Fatal(err)
	}
	if s := c.SMTP; s.Port != 1025 || s.PoolSize != 8 || s.MaxPerConn != 100 || s.TLS != config.SMTPTLSOpportunistic || s.MsgIDDomain != "notify.local" {
		t.Errorf("smtp defaults = %+v", s)
	}
	e := minimal()
	e["SMTP_FROM"] = "not an address"
	e["SMTP_TLS"] = "sometimes"
	e["SMTP_MSGID_DOMAIN"] = "a@b"
	_, err = config.Load(env(e))
	for _, key := range []string{"SMTP_FROM", "SMTP_TLS", "SMTP_MSGID_DOMAIN"} {
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("error doesn't mention %s: %v", key, err)
		}
	}
}

func TestLoad_FCM(t *testing.T) {
	t.Parallel()
	c, err := config.Load(env(minimal()))
	if err != nil {
		t.Fatal(err)
	}
	if f := c.FCM; f.Endpoint != "http://localhost:8090" || f.Concurrency != 4 || f.CredentialsFile != "" {
		t.Errorf("fcm defaults = %+v (the default must be the sink: no Firebase needed locally)", f)
	}

	e := minimal()
	e["FCM_ENDPOINT"] = config.FCMGoogleEndpoint
	e["FCM_CONCURRENCY"] = "0"
	_, err = config.Load(env(e))
	for _, key := range []string{"FCM_CREDENTIALS_FILE", "FCM_CONCURRENCY"} {
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("error doesn't mention %s: %v", key, err)
		}
	}

	e["FCM_CREDENTIALS_FILE"] = "/secrets/fcm.json"
	e["FCM_CONCURRENCY"] = "8"
	if _, err := config.Load(env(e)); err != nil {
		t.Errorf("Google endpoint with credentials: %v", err)
	}
}

func TestLoad_SMSBreakerReceipts(t *testing.T) {
	t.Parallel()
	c, err := config.Load(env(minimal()))
	if err != nil {
		t.Fatal(err)
	}
	if s := c.SMS; s.Primary != config.SMSMSG91 || s.Secondary != config.SMSTwilio ||
		s.MSG91.BaseURL != "http://localhost:8090" || s.Twilio.From != "+15005550006" || s.MSG91.RPS != 50 {
		t.Errorf("sms defaults = %+v (the default providers must be the sink's fakes)", s)
	}
	if b := c.Breaker; b.Window != 30*time.Second || b.MinRequests != 20 || b.FailRatio != 0.5 || b.Consecutive != 5 {
		t.Errorf("breaker = %+v", b)
	}
	if r := c.Receipts; r.ReconcileEvery != 10*time.Second || r.MaxAge != 10*time.Minute {
		t.Errorf("receipts = %+v", r)
	}
	if !c.Worker.Has(config.RoleReconciler) {
		t.Error("the reconciler isn't a default role")
	}

	e := minimal()
	e["SMS_PRIMARY"] = "sns"
	e["SMS_SECONDARY"] = "twilio"
	e["MSG91_RPS"] = "0"
	e["BREAKER_FAIL_RATIO"] = "1.5"
	e["BREAKER_WINDOW"] = "500ms"
	e["RECEIPT_MAX_AGE"] = "5s"
	e["TWILIO_FROM"] = "Notify"
	_, err = config.Load(env(e))
	for _, key := range []string{"SMS_PRIMARY", "MSG91_RPS", "BREAKER_FAIL_RATIO", "BREAKER_WINDOW", "RECEIPT_MAX_AGE", "TWILIO_FROM"} {
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("error doesn't mention %s: %v", key, err)
		}
	}

	e = minimal()
	e["SMS_PRIMARY"] = "twilio"
	if _, err := config.Load(env(e)); err == nil || !strings.Contains(err.Error(), "SMS_SECONDARY") {
		t.Errorf("secondary == primary accepted: %v", err)
	}
	e["SMS_SECONDARY"] = "none"
	if c, err := config.Load(env(e)); err != nil || c.SMS.Secondary != "" {
		t.Errorf("no failover: %v %q", err, c.SMS.Secondary)
	}
}

func TestLoad_Demo(t *testing.T) {
	t.Parallel()
	c, err := config.Load(env(minimal()))
	if err != nil || c.Demo.Enabled {
		t.Fatalf("demo must be off by default: %+v, %v", c.Demo, err)
	}

	e := minimal()
	e["DEMO_ENABLED"] = "true"
	_, err = config.Load(env(e))
	for _, key := range []string{"DEMO_API_KEY", "FIREBASE_API_KEY", "FIREBASE_APP_ID", "FIREBASE_VAPID_KEY"} {
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("error doesn't mention %s: %v", key, err)
		}
	}

	e["DEMO_API_KEY"] = "demo-key"
	e["FIREBASE_API_KEY"] = "AIza-not-secret"
	e["FCM_PROJECT_ID"] = "notify-demo"
	e["FIREBASE_MESSAGING_SENDER_ID"] = "123"
	e["FIREBASE_APP_ID"] = "1:123:web:abc"
	e["FIREBASE_VAPID_KEY"] = "BPublicKey"
	c, err = config.Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if c.Demo.Firebase.ProjectID != "notify-demo" {
		t.Errorf("FIREBASE_PROJECT_ID should default to FCM_PROJECT_ID, got %q", c.Demo.Firebase.ProjectID)
	}

	e["DEMO_ENABLED"] = "maybe"
	if _, err := config.Load(env(e)); err == nil || !strings.Contains(err.Error(), "DEMO_ENABLED") {
		t.Errorf("a bad boolean: %v", err)
	}
}
