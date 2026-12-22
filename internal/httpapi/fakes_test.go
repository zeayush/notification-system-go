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
	"github.com/zeayush/notification-system-go/internal/dispatch"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/template"
	"github.com/zeayush/notification-system-go/internal/tracking"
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

// fakeTemplates is a TemplateAdmin that records what it was given. Template
// knows only "booking_confirmed"; err, if set, fails every call.
type fakeTemplates struct {
	mu       sync.Mutex
	created  []string
	versions [][]domain.TemplateSource
	warnings []template.Warning
	previews []template.Preview
	lastVars template.Vars
	err      error
}

func (f *fakeTemplates) CreateTemplate(_ context.Context, key, _ string, _ []domain.Channel) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.created = append(f.created, key)
	return nil
}

func (f *fakeTemplates) CreateVersion(_ context.Context, _ string, srcs []domain.TemplateSource) (int, []template.Warning, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, nil, f.err
	}
	f.versions = append(f.versions, srcs)
	return len(f.versions), f.warnings, nil
}

func (f *fakeTemplates) Publish(context.Context, string, int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *fakeTemplates) Template(_ context.Context, key string) (domain.TemplateInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return domain.TemplateInfo{}, f.err
	}
	if key != "booking_confirmed" {
		return domain.TemplateInfo{}, domain.ErrTemplateNotFound
	}
	return domain.TemplateInfo{Key: key, Category: "transactional", DefaultChannels: []domain.Channel{domain.ChannelEmail}}, nil
}

func (f *fakeTemplates) Preview(_ context.Context, _ string, _ int, v template.Vars) ([]template.Preview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	f.lastVars = v
	return f.previews, nil
}

// fakeDispatch is a Dispatcher that records each send and returns result.
type fakeDispatch struct {
	mu      sync.Mutex
	cmds    []dispatch.SendCommand
	clients []uuid.UUID
	result  dispatch.Result
	err     error
}

func (f *fakeDispatch) Send(_ context.Context, clientID uuid.UUID, cmd dispatch.SendCommand) (dispatch.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmds = append(f.cmds, cmd)
	f.clients = append(f.clients, clientID)
	return f.result, f.err
}

// fakeNotifications holds one notification, owned by n.ClientID, and applies
// the tenancy filter as the store does. It records the last history query.
type fakeNotifications struct {
	mu         sync.Mutex
	n          domain.Notification
	views      []domain.DeliveryView
	history    []domain.Delivery
	lastClient *uuid.UUID
	lastBefore *domain.DeliveryCursor
	lastLimit  int
}

func (f *fakeNotifications) GetNotification(_ context.Context, id uuid.UUID, clientID *uuid.UUID) (domain.Notification, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id != f.n.ID || (clientID != nil && *clientID != f.n.ClientID) {
		return domain.Notification{}, domain.ErrNotFound
	}
	return f.n, nil
}

func (f *fakeNotifications) NotificationTimeline(context.Context, uuid.UUID) ([]domain.DeliveryView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.views, nil
}

func (f *fakeNotifications) UserDeliveries(_ context.Context, _ string, clientID *uuid.UUID,
	before *domain.DeliveryCursor, limit int,
) ([]domain.Delivery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastClient, f.lastBefore, f.lastLimit = clientID, before, limit
	return f.history[:min(limit, len(f.history))], nil
}

// harness is a Server wired to fakes, with one send-scoped and one admin key.
type harness struct {
	srv           *Server
	handler       http.Handler
	auth          *fakeAuth
	users         *fakeUsers
	templates     *fakeTemplates
	dispatch      *fakeDispatch
	notifications *fakeNotifications
	receipts      *fakeReceipts
	signer        *tracking.Signer
	reg           *prometheus.Registry
	clock         *clock.Manual
	sendKey       string
	adminKey      string
	demoKey       string
	sendClient    uuid.UUID
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	sendKey, sendHash := apikey.Generate()
	adminKey, adminHash := apikey.Generate()
	demoKey, demoHash := apikey.Generate()
	sendClient := uuid.Must(uuid.NewV7())
	h := &harness{
		auth: &fakeAuth{clients: map[[32]byte]domain.Client{
			sendHash:  {ID: sendClient, Name: "hotel", Scopes: []domain.Scope{domain.ScopeSend}},
			adminHash: {ID: uuid.Must(uuid.NewV7()), Name: "admin", Scopes: []domain.Scope{domain.ScopeAdmin}},
			demoHash:  {ID: uuid.Must(uuid.NewV7()), Name: "demo", Scopes: []domain.Scope{domain.ScopeDemo}},
		}},
		users:         newFakeUsers(),
		templates:     &fakeTemplates{},
		dispatch:      &fakeDispatch{},
		notifications: &fakeNotifications{},
		receipts:      &fakeReceipts{},
		signer:        testSigner(t),
		reg:           prometheus.NewRegistry(),
		clock:         clock.NewManual(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
		sendKey:       sendKey,
		adminKey:      adminKey,
		demoKey:       demoKey,
		sendClient:    sendClient,
	}
	h.srv = New("127.0.0.1:0", h.deps())
	h.srv.ready.Store(true)
	h.handler = h.srv.Handler()
	return h
}

// deps returns Deps wired to the harness's fakes; tests that need a variant
// change a field and call New themselves.
func (h *harness) deps() Deps {
	return Deps{
		Log:           slog.New(slog.DiscardHandler),
		Registry:      h.reg,
		Auth:          h.auth,
		Users:         h.users,
		Templates:     h.templates,
		Dispatch:      h.dispatch,
		Notifications: h.notifications,
		PingPostgres:  func(context.Context) error { return nil },
		Receipts:      h.receipts,
		Signer:        h.signer,
		Clock:         h.clock,
		IDs:           &ids.Seq{},
	}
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
