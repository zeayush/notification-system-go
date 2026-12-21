package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/zeayush/notification-system-go/internal/apikey"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
)

// fakeAuth is an AuthStore over a fixed set of keys that counts lookups.
type fakeAuth struct {
	clients map[[32]byte]domain.Client
	lookups atomic.Int64
	err     error
}

func (f *fakeAuth) ClientByKeyHash(_ context.Context, h [32]byte) (domain.Client, error) {
	f.lookups.Add(1)
	if f.err != nil {
		return domain.Client{}, f.err
	}
	c, ok := f.clients[h]
	if !ok {
		return domain.Client{}, domain.ErrNotFound
	}
	return c, nil
}

// fakeUsers is an in-memory UserStore. block, if set, makes GetUser wait on it.
type fakeUsers struct {
	mu    sync.Mutex
	users map[string]domain.User
	prefs map[string]domain.Preferences
	block chan struct{}
	err   error
}

func newFakeUsers() *fakeUsers {
	return &fakeUsers{users: map[string]domain.User{}, prefs: map[string]domain.Preferences{}}
}

func (f *fakeUsers) UpsertUser(_ context.Context, u domain.User) (domain.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return domain.User{}, f.err
	}
	f.users[u.ID] = u
	return u, nil
}

func (f *fakeUsers) GetUser(ctx context.Context, id string) (domain.User, error) {
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return domain.User{}, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return domain.User{}, f.err
	}
	u, ok := f.users[id]
	if !ok {
		return domain.User{}, domain.ErrNotFound
	}
	return u, nil
}

func (f *fakeUsers) DeleteUser(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.users[id]; !ok {
		return domain.ErrNotFound
	}
	delete(f.users, id)
	return nil
}

func (f *fakeUsers) RegisterDevice(_ context.Context, d domain.Device) (domain.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.users[d.UserID]; !ok {
		return domain.Device{}, domain.ErrNotFound
	}
	d.ID = uuid.Must(uuid.NewV7())
	return d, nil
}

func (f *fakeUsers) RemoveDevice(context.Context, string, string) error { return nil }

func (f *fakeUsers) GetPreferences(_ context.Context, id string) (domain.EffectivePreferences, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.users[id]; !ok {
		return domain.EffectivePreferences{}, domain.ErrNotFound
	}
	return domain.EffectivePreferences{Values: f.prefs[id], Mandatory: []string{"security"}}, nil
}

func (f *fakeUsers) SetPreferences(_ context.Context, id string, p domain.Preferences) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := p["security"]; ok {
		return &domain.ValidationError{Field: "security", Msg: "mandatory category cannot be changed"}
	}
	f.prefs[id] = p
	return nil
}

// harness is a Server wired to fakes, with one send-scoped and one admin key.
type harness struct {
	srv      *Server
	handler  http.Handler
	auth     *fakeAuth
	users    *fakeUsers
	reg      *prometheus.Registry
	clock    *clock.Manual
	sendKey  string
	adminKey string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	sendKey, sendHash := apikey.Generate()
	adminKey, adminHash := apikey.Generate()
	h := &harness{
		auth: &fakeAuth{clients: map[[32]byte]domain.Client{
			sendHash:  {ID: uuid.Must(uuid.NewV7()), Name: "hotel", Scopes: []domain.Scope{domain.ScopeSend}},
			adminHash: {ID: uuid.Must(uuid.NewV7()), Name: "admin", Scopes: []domain.Scope{domain.ScopeAdmin}},
		}},
		users:    newFakeUsers(),
		reg:      prometheus.NewRegistry(),
		clock:    clock.NewManual(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
		sendKey:  sendKey,
		adminKey: adminKey,
	}
	h.srv = New("127.0.0.1:0", Deps{
		Log:          slog.New(slog.DiscardHandler),
		Registry:     h.reg,
		Auth:         h.auth,
		Users:        h.users,
		PingPostgres: func(context.Context) error { return nil },
		Clock:        h.clock,
		IDs:          &ids.Seq{},
	})
	h.srv.ready.Store(true)
	h.handler = h.srv.Handler()
	return h
}

// do sends a request through the full middleware chain.
func (h *harness) do(t *testing.T, method, path, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequestWithContext(t.Context(), method, path, rd)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

func newReq(t *testing.T, method, path string) *http.Request {
	t.Helper()
	return httptest.NewRequestWithContext(t.Context(), method, path, nil)
}

func serve(h *harness, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}
