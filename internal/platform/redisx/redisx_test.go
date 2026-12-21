package redisx_test

import (
	"testing"

	"github.com/zeayush/notification-system-go/internal/platform/redisx"
	"github.com/zeayush/notification-system-go/internal/testutil/redistest"
)

func TestMain(m *testing.M) { redistest.Main(m) }

func TestOpen_BadURLIsAConfigError(t *testing.T) {
	t.Parallel()
	c, err := redisx.Open(t.Context(), redisx.Config{URL: "http://not-redis"})
	if err == nil || c != nil {
		t.Fatalf("Open(bad url) = %v, %v; want nil client and an error", c, err)
	}
}

func TestOpen_UnreachableReturnsClientAndError(t *testing.T) {
	t.Parallel()
	// Port 1 on loopback: nothing listens there, so the dial fails fast.
	c, err := redisx.Open(t.Context(), redisx.Config{URL: "redis://127.0.0.1:1/0"})
	if err == nil {
		t.Fatal("Open(unreachable) = nil error")
	}
	if c == nil {
		t.Fatal("Open(unreachable) returned no client; the API must be able to start without Redis")
	}
	_ = c.Close()
}

func TestOpen_Connects(t *testing.T) {
	t.Parallel()
	leased := redistest.New(t) // lease a DB so parallel tests don't share it
	opts := leased.Options()
	c, err := redisx.Open(t.Context(), redisx.Config{URL: redistest.URL(opts.DB), PoolSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Set(t.Context(), "k", "v", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if got, _ := leased.Get(t.Context(), "k").Result(); got != "v" {
		t.Fatalf("leased client sees %q; want v (same logical DB)", got)
	}
}
