package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/apikey"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
)

const (
	// authCacheTTL bounds how long a disabled key keeps working in a running
	// process. Without a cache every request costs a database round trip.
	authCacheTTL = 60 * time.Second
	// authCacheMax bounds memory. Only valid keys are cached, so random keys
	// can't grow the cache; this is a backstop.
	authCacheMax = 10_000
)

// authenticator checks API keys, caching positive results for authCacheTTL.
type authenticator struct {
	store AuthStore
	clock clock.Clock
	errs  *errorWriter

	mu    sync.Mutex
	cache map[[32]byte]cacheEntry
}

type cacheEntry struct {
	client  domain.Client
	expires time.Time
}

func newAuthenticator(store AuthStore, clk clock.Clock, errs *errorWriter) *authenticator {
	return &authenticator{store: store, clock: clk, errs: errs, cache: map[[32]byte]cacheEntry{}}
}

// require returns middleware that admits only clients holding one of scopes.
// A missing, malformed, unknown or disabled key is 401; a missing scope is
// 403.
func (a *authenticator) require(scopes ...domain.Scope) middleware {
	if len(scopes) == 0 {
		panic("require: no scope")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := a.authenticate(r)
			if err != nil {
				a.errs.write(w, r, err)
				return
			}
			if info := infoFrom(r.Context()); info != nil {
				info.client = c.Name
			}
			if !slices.ContainsFunc(scopes, c.HasScope) {
				a.errs.write(w, r, domain.ErrForbidden)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientKey, c)))
		})
	}
}

// clientKey holds the authenticated domain.Client in the request context.
const clientKey ctxKey = 1

// clientFrom returns the client require admitted. Every route that calls it
// sits behind require, so a missing client is a wiring bug, reported as a 500
// by the caller rather than served as someone else.
func clientFrom(ctx context.Context) (domain.Client, error) {
	c, ok := ctx.Value(clientKey).(domain.Client)
	if !ok {
		return domain.Client{}, errors.New("no authenticated client in the request context")
	}
	return c, nil
}

// tenancy is the client filter for reads (A13): the client's own ID, or nil
// for an admin, who sees every client's data.
func tenancy(c domain.Client) *uuid.UUID {
	if c.HasScope(domain.ScopeAdmin) {
		return nil
	}
	return &c.ID
}

func (a *authenticator) authenticate(r *http.Request) (domain.Client, error) {
	scheme, raw, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || !apikey.WellFormed(raw) {
		return domain.Client{}, errUnauthorized
	}
	hash := apikey.Hash(raw)
	if c, ok := a.cached(hash); ok {
		return c, nil
	}
	c, err := a.store.ClientByKeyHash(r.Context(), hash)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return domain.Client{}, errUnauthorized
	case err != nil:
		return domain.Client{}, fmt.Errorf("authenticate: %w", err)
	case c.Disabled:
		return domain.Client{}, errUnauthorized // not cached: only positive results are
	}
	a.remember(hash, c)
	return c, nil
}

func (a *authenticator) cached(hash [32]byte) (domain.Client, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, ok := a.cache[hash]
	if !ok || !a.clock.Now().Before(e.expires) {
		return domain.Client{}, false
	}
	return e.client, true
}

func (a *authenticator) remember(hash [32]byte, c domain.Client) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.clock.Now()
	if len(a.cache) >= authCacheMax {
		a.evictLocked(now)
	}
	a.cache[hash] = cacheEntry{client: c, expires: now.Add(authCacheTTL)}
}

// evictLocked drops expired entries and, if the cache is still full, the entry
// closest to expiry. O(n), but it runs only with authCacheMax live keys.
func (a *authenticator) evictLocked(now time.Time) {
	var (
		oldest    [32]byte
		oldestExp time.Time
	)
	for h, e := range a.cache {
		if !now.Before(e.expires) {
			delete(a.cache, h)
			continue
		}
		if oldestExp.IsZero() || e.expires.Before(oldestExp) {
			oldest, oldestExp = h, e.expires
		}
	}
	if len(a.cache) >= authCacheMax {
		delete(a.cache, oldest)
	}
}
