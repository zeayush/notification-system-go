package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/dispatch"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/fanout"
)

type fakeBroadcaster struct {
	mu       sync.Mutex
	cmd      fanout.BroadcastCommand
	result   dispatch.Result
	progress domain.BroadcastProgress
	tenancy  *uuid.UUID
	cancel   error
}

func (f *fakeBroadcaster) Create(_ context.Context, _ uuid.UUID, cmd fanout.BroadcastCommand) (dispatch.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmd = cmd
	return f.result, nil
}

func (f *fakeBroadcaster) Progress(_ context.Context, _ uuid.UUID, clientID *uuid.UUID) (domain.BroadcastProgress, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tenancy = clientID
	return f.progress, nil
}

func (f *fakeBroadcaster) Cancel(context.Context, uuid.UUID) (domain.NotificationStatus, error) {
	if f.cancel != nil {
		return "", f.cancel
	}
	return domain.NotificationCancelling, nil
}

func broadcastHarness(t *testing.T) (*harness, *fakeBroadcaster) {
	t.Helper()
	h := newHarness(t)
	fb := &fakeBroadcaster{result: dispatch.Result{Body: []byte(`{"id":"b1","status":"ACCEPTED"}`)}}
	d := h.deps()
	d.Registry = nil // a fresh registry: h's already holds the metrics
	d.Broadcasts = fb
	h.handler = New("127.0.0.1:0", d).Handler()
	return h, fb
}

func TestBroadcastCreate(t *testing.T) {
	t.Parallel()
	h, fb := broadcastHarness(t)
	body := `{"idempotency_key":"promo-1","kind":"promo","channels":["push","email"],
	          "audience":{"user_ids":["u1","u2"]},"data":{"code":"X"}}`

	rec := h.do(t, http.MethodPost, "/v1/broadcasts", h.adminKey, body)
	if rec.Code != http.StatusAccepted || rec.Body.String() != `{"id":"b1","status":"ACCEPTED"}` {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	if !slices.Equal(fb.cmd.Audience.UserIDs, []string{"u1", "u2"}) || fb.cmd.TemplateKey != "promo" ||
		len(fb.cmd.Channels) != 2 || fb.cmd.Data["code"] != "X" {
		t.Errorf("command = %+v", fb.cmd)
	}

	fb.result.Replayed = true
	rec = h.do(t, http.MethodPost, "/v1/broadcasts", h.adminKey, body)
	if rec.Code != http.StatusOK || rec.Header().Get(headerReplayed) != "true" {
		t.Errorf("replay = %d, header %q", rec.Code, rec.Header().Get(headerReplayed))
	}

	if rec := h.do(t, http.MethodPost, "/v1/broadcasts", h.sendKey, body); rec.Code != http.StatusForbidden {
		t.Errorf("create with a send key = %d, want 403", rec.Code)
	}
}

func TestBroadcastProgressAndCancel(t *testing.T) {
	t.Parallel()
	h, fb := broadcastHarness(t)
	id := uuid.Must(uuid.NewV7())
	fb.progress = domain.BroadcastProgress{
		Status: domain.NotificationFanningOut, ChunksTotal: 3, ChunksDone: 1,
		ByStatus:  map[domain.Status]int64{domain.StatusPending: 900, domain.StatusSkipped: 100},
		CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}

	rec := h.do(t, http.MethodGet, "/v1/broadcasts/"+id.String(), h.sendKey, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("progress = %d %s", rec.Code, rec.Body)
	}
	var got broadcastResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "FANNING_OUT" || got.ChunksTotal != 3 || got.Deliveries["PENDING"] != 900 {
		t.Errorf("progress = %+v", got)
	}
	if fb.tenancy == nil || *fb.tenancy != h.sendClient {
		t.Errorf("tenancy = %v, want the send client (A13)", fb.tenancy)
	}

	if rec := h.do(t, http.MethodPost, "/v1/broadcasts/"+id.String()+"/cancel", h.adminKey, ""); rec.Code != http.StatusAccepted {
		t.Errorf("cancel = %d %s", rec.Code, rec.Body)
	}
	fb.cancel = fmt.Errorf("request cancel: %w", domain.ErrConflict)
	if rec := h.do(t, http.MethodPost, "/v1/broadcasts/"+id.String()+"/cancel", h.adminKey, ""); rec.Code != http.StatusConflict {
		t.Errorf("cancel of a finished broadcast = %d, want 409", rec.Code)
	}
	if rec := h.do(t, http.MethodGet, "/v1/broadcasts/not-a-uuid", h.sendKey, ""); rec.Code != http.StatusNotFound {
		t.Errorf("bad id = %d, want 404", rec.Code)
	}
}
