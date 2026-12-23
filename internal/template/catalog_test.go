package template

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
)

type fakeMeta struct {
	mu    sync.Mutex
	metas map[string]domain.TemplateMeta
	calls int
}

func (f *fakeMeta) ActiveMeta(_ context.Context, key string) (domain.TemplateMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	m, ok := f.metas[key]
	if !ok {
		return domain.TemplateMeta{}, fmt.Errorf("active meta: %w", domain.ErrTemplateNotFound)
	}
	return m, nil
}

func (f *fakeMeta) VersionMeta(ctx context.Context, key string, version int) (domain.TemplateMeta, error) {
	m, err := f.ActiveMeta(ctx, key)
	if err != nil || version > m.ActiveVersion {
		return domain.TemplateMeta{}, fmt.Errorf("version meta: %w", domain.ErrTemplateNotFound)
	}
	m.ActiveVersion = version
	return m, nil
}

func (f *fakeMeta) publish(key string, version int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.metas[key]
	m.ActiveVersion = version
	f.metas[key] = m
}

func (f *fakeMeta) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func TestCatalogServesFromCacheUntilTTL(t *testing.T) {
	t.Parallel()
	store := &fakeMeta{metas: map[string]domain.TemplateMeta{"booking_confirmed": {Key: "booking_confirmed", ActiveVersion: 1}}}
	clk := clock.NewManual(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	c := NewCatalog(store, clk)

	version := func() int {
		t.Helper()
		m, err := c.Meta(t.Context(), "booking_confirmed")
		if err != nil {
			t.Fatal(err)
		}
		return m.ActiveVersion
	}

	if v := version(); v != 1 {
		t.Fatalf("version = %d, want 1", v)
	}
	store.publish("booking_confirmed", 2)
	clk.Advance(CatalogTTL - time.Millisecond)
	if v := version(); v != 1 {
		t.Errorf("version before the TTL = %d, want the cached 1", v)
	}
	if got := store.Calls(); got != 1 {
		t.Errorf("store calls = %d, want 1", got)
	}
	clk.Advance(time.Millisecond)
	if v := version(); v != 2 {
		t.Errorf("version at the TTL = %d, want 2", v)
	}
}

func TestCatalogVersionIsCachedForEver(t *testing.T) {
	t.Parallel()
	store := &fakeMeta{metas: map[string]domain.TemplateMeta{"promo": {Key: "promo", ActiveVersion: 2}}}
	clk := clock.NewManual(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	c := NewCatalog(store, clk)

	for range 3 {
		m, err := c.Version(t.Context(), "promo", 1)
		if err != nil {
			t.Fatal(err)
		}
		if m.ActiveVersion != 1 {
			t.Fatalf("version = %d, want the pinned 1", m.ActiveVersion)
		}
		clk.Advance(time.Hour)
	}
	if got := store.Calls(); got != 1 {
		t.Errorf("store calls = %d, want 1", got)
	}
	if _, err := c.Version(t.Context(), "promo", 9); !errors.Is(err, domain.ErrTemplateNotFound) {
		t.Errorf("unknown version: %v, want ErrTemplateNotFound", err)
	}
}

func TestCatalogDoesNotCacheNotFound(t *testing.T) {
	t.Parallel()
	store := &fakeMeta{metas: map[string]domain.TemplateMeta{}}
	c := NewCatalog(store, clock.NewManual(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)))
	for range 2 {
		if _, err := c.Meta(t.Context(), "nope"); !errors.Is(err, domain.ErrTemplateNotFound) {
			t.Fatalf("Meta = %v, want ErrTemplateNotFound", err)
		}
	}
	if got := store.Calls(); got != 2 {
		t.Errorf("store calls = %d, want 2", got)
	}

	store.publish("nope", 1) // created and published: usable at once
	if _, err := c.Meta(t.Context(), "nope"); err != nil {
		t.Errorf("Meta after publish: %v", err)
	}
}
