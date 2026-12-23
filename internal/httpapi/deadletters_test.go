package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
)

type fakeDeadLetters struct {
	mu      sync.Mutex
	rows    []domain.DeliveryView
	channel domain.Channel
	since   *time.Time
	before  *domain.DeliveryCursor
	limit   int

	redriven []uuid.UUID
	err      error // from Redrive
}

func (f *fakeDeadLetters) DeadLetters(_ context.Context, ch domain.Channel, since *time.Time,
	before *domain.DeliveryCursor, limit int,
) ([]domain.DeliveryView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.channel, f.since, f.before, f.limit = ch, since, before, limit
	return f.rows[:min(limit, len(f.rows))], nil
}

func (f *fakeDeadLetters) Redrive(_ context.Context, id uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redriven = append(f.redriven, id)
	return f.err
}

func deadLetterHarness(t *testing.T) (*harness, *fakeDeadLetters) {
	t.Helper()
	h := newHarness(t)
	f := &fakeDeadLetters{}
	d := h.deps()
	d.Registry = nil // the harness's registry already holds this package's metrics
	d.DeadLetters, d.Redrive = f, f
	srv := New("127.0.0.1:0", d)
	srv.ready.Store(true)
	h.handler = srv.Handler()
	return h, f
}

func TestDeadLetters_ListsAndPages(t *testing.T) {
	t.Parallel()
	h, f := deadLetterHarness(t)
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	for i := range 3 {
		f.rows = append(f.rows, domain.DeliveryView{
			Delivery: domain.Delivery{
				ID: uuid.New(), NotificationID: uuid.New(), Channel: domain.ChannelSMS, Status: domain.StatusFailed,
				Address: "+919812345678", Attempts: 4, MaxAttempts: 4,
			},
			Provider: "msg91", LastError: "max_attempts: http_503", UpdatedAt: at.Add(-time.Duration(i) * time.Minute),
		})
	}

	rec := h.do(t, http.MethodGet, "/admin/deliveries?status=FAILED&channel=sms&since=2026-03-01T09:00:00Z&limit=2", h.adminKey, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var page deliveriesPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Deliveries) != 2 || page.NextCursor == "" {
		t.Fatalf("page = %+v; want 2 rows and a cursor", page)
	}
	d := page.Deliveries[0]
	if d.Provider != "msg91" || d.LastError == "" || d.Attempts != 4 || d.Address == "+919812345678" {
		t.Errorf("row = %+v; want provider, last error, attempts and a masked address", d)
	}
	if f.channel != domain.ChannelSMS || f.since == nil || f.limit != 2 {
		t.Errorf("store got channel %q since %v limit %d", f.channel, f.since, f.limit)
	}

	h.do(t, http.MethodGet, "/admin/deliveries?before="+page.NextCursor, h.adminKey, "")
	if f.before == nil || !f.before.CreatedAt.Equal(f.rows[1].UpdatedAt) || f.before.ID != f.rows[1].ID {
		t.Errorf("cursor = %+v; want the last row's (updated_at, id)", f.before)
	}

	for _, q := range []string{"status=SENT", "channel=fax", "since=yesterday", "limit=0", "before=junk"} {
		if rec := h.do(t, http.MethodGet, "/admin/deliveries?"+q, h.adminKey, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d; want 400", q, rec.Code)
		}
	}
	if rec := h.do(t, http.MethodGet, "/admin/deliveries", h.sendKey, ""); rec.Code != http.StatusForbidden {
		t.Errorf("send key: status %d; want 403", rec.Code)
	}
}

func TestDeadLetters_Retry(t *testing.T) {
	t.Parallel()
	h, f := deadLetterHarness(t)
	id := uuid.New()
	rec := h.do(t, http.MethodPost, "/admin/deliveries/"+id.String()+"/retry", h.adminKey, "")
	if rec.Code != http.StatusAccepted || len(f.redriven) != 1 || f.redriven[0] != id {
		t.Fatalf("retry = %d %s, redriven %v", rec.Code, rec.Body, f.redriven)
	}

	f.err = domain.ErrConflict
	if rec := h.do(t, http.MethodPost, "/admin/deliveries/"+id.String()+"/retry", h.adminKey, ""); rec.Code != http.StatusConflict {
		t.Errorf("not FAILED: status %d; want 409", rec.Code)
	}
	if rec := h.do(t, http.MethodPost, "/admin/deliveries/not-a-uuid/retry", h.adminKey, ""); rec.Code != http.StatusNotFound {
		t.Errorf("bad id: status %d; want 404", rec.Code)
	}
}
