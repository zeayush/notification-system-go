package config_test

import (
	"bytes"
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
