package httpapi

import (
	"net/http"
	"testing"
	"time"

	"github.com/zeayush/notification-system-go/internal/apikey"
	"github.com/zeayush/notification-system-go/internal/domain"
)

func TestAuth_RejectsBadCredentials(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	unknown, _ := apikey.Generate()
	tests := map[string]string{
		"missing header": "",
		"wrong scheme":   "Basic " + h.sendKey,
		"malformed key":  "Bearer hello",
		"unknown key":    "Bearer " + unknown,
	}
	for name, header := range tests {
		req := newReq(t, http.MethodGet, "/v1/users/u1")
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		rec := serve(h, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d; want 401", name, rec.Code)
		}
		if rec.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("%s: no WWW-Authenticate header", name)
		}
	}
	// A malformed key never reaches the store.
	if n := h.auth.lookups.Load(); n != 1 {
		t.Errorf("store lookups = %d; want 1 (only the well-formed unknown key)", n)
	}
}

func TestAuth_SchemeIsCaseInsensitive(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.users.users["u1"] = domain.User{ID: "u1"}
	req := newReq(t, http.MethodGet, "/v1/users/u1")
	req.Header.Set("Authorization", "bearer "+h.sendKey)
	if rec := serve(h, req); rec.Code != http.StatusOK {
		t.Fatalf("status %d; want 200", rec.Code)
	}
}

func TestAuth_DisabledClientIsUnauthorized(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	key, hash := apikey.Generate()
	h.auth.clients[hash] = domain.Client{Name: "old", Scopes: []domain.Scope{domain.ScopeSend}, Disabled: true}
	if rec := h.do(t, http.MethodGet, "/v1/users/u1", key, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d; want 401", rec.Code)
	}
}

func TestAuth_MissingScopeIsForbidden(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	key, hash := apikey.Generate()
	h.auth.clients[hash] = domain.Client{Name: "reader", Scopes: nil}
	if rec := h.do(t, http.MethodGet, "/v1/users/u1", key, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("status %d; want 403", rec.Code)
	}
}

func TestAuth_CachesPositiveResultsUntilTTL(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.users.users["u1"] = domain.User{ID: "u1"}

	for range 3 {
		if rec := h.do(t, http.MethodGet, "/v1/users/u1", h.sendKey, ""); rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
	}
	if n := h.auth.lookups.Load(); n != 1 {
		t.Fatalf("store lookups = %d; want 1 (cache hits)", n)
	}

	h.clock.Advance(authCacheTTL + time.Second)
	h.do(t, http.MethodGet, "/v1/users/u1", h.sendKey, "")
	if n := h.auth.lookups.Load(); n != 2 {
		t.Fatalf("store lookups = %d after TTL; want 2", n)
	}
}

func TestAuth_StoreOutageIsUnavailableNotUnauthorized(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.auth.err = domain.ErrUnavailable
	rec := h.do(t, http.MethodGet, "/v1/users/u1", h.sendKey, "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d; want 503 (a client must retry, not drop its key)", rec.Code)
	}
}

func TestAuthenticator_EvictsWhenFull(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := newAuthenticator(h.auth, h.clock, &errorWriter{})
	for i := range authCacheMax + 5 {
		var hash [32]byte
		hash[0], hash[1], hash[2] = byte(i), byte(i>>8), byte(i>>16)
		a.remember(hash, domain.Client{})
	}
	if n := len(a.cache); n > authCacheMax {
		t.Fatalf("cache holds %d entries; bound is %d", n, authCacheMax)
	}
}
