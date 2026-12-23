package template

import (
	"context"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
)

// CatalogTTL is how long the catalog serves a template's active version before
// asking the store again. A publish takes effect on every API replica within
// this long; the publish response says so.
const CatalogTTL = 5 * time.Second

// Catalog answers accept-time questions (which version is active, which
// channels it has, what data it needs) from a short-lived cache, so accepting a
// notification costs no template query. It is safe for concurrent use.
//
// Not-found is never cached: a template is usable the moment it's published,
// and a client sending made-up keys can't grow the cache.
type Catalog struct {
	store MetaStore
	clock clock.Clock
	group singleflight.Group

	mu       sync.Mutex
	items    map[string]catalogEntry
	versions map[versionKey]domain.TemplateMeta // immutable, so never expired
}

type versionKey struct {
	key     string
	version int
}

type catalogEntry struct {
	meta    domain.TemplateMeta
	expires time.Time
}

// NewCatalog returns a Catalog over store.
func NewCatalog(store MetaStore, clk clock.Clock) *Catalog {
	if store == nil || clk == nil {
		panic("template.NewCatalog: nil dependency")
	}
	return &Catalog{
		store: store, clock: clk,
		items: make(map[string]catalogEntry), versions: make(map[versionKey]domain.TemplateMeta),
	}
}

// Version returns one version of key, active or not. Versions never change once
// created, so the cache keeps them for the life of the process; it is bounded by
// the number of versions that broadcasts actually use.
func (c *Catalog) Version(ctx context.Context, key string, version int) (domain.TemplateMeta, error) {
	vk := versionKey{key, version}
	c.mu.Lock()
	m, ok := c.versions[vk]
	c.mu.Unlock()
	if ok {
		return m, nil
	}
	return shared(ctx, &c.group, fmt.Sprintf("%s@%d", key, version), func(ctx context.Context) (domain.TemplateMeta, error) {
		m, err := c.store.VersionMeta(ctx, key, version)
		if err != nil {
			return domain.TemplateMeta{}, fmt.Errorf("template %q v%d: %w", key, version, err)
		}
		c.mu.Lock()
		c.versions[vk] = m
		c.mu.Unlock()
		return m, nil
	})
}

// Meta returns the active version of key, or domain.ErrTemplateNotFound if the
// key is unknown or nothing is published. The result is shared with other
// callers: don't modify its slices or maps.
func (c *Catalog) Meta(ctx context.Context, key string) (domain.TemplateMeta, error) {
	c.mu.Lock()
	e, ok := c.items[key]
	c.mu.Unlock()
	if ok && c.clock.Now().Before(e.expires) {
		return e.meta, nil
	}
	return shared(ctx, &c.group, key, func(ctx context.Context) (domain.TemplateMeta, error) {
		m, err := c.store.ActiveMeta(ctx, key)
		if err != nil {
			return domain.TemplateMeta{}, fmt.Errorf("template %q: %w", key, err)
		}
		c.mu.Lock()
		c.items[key] = catalogEntry{meta: m, expires: c.clock.Now().Add(CatalogTTL)}
		c.mu.Unlock()
		return m, nil
	})
}
