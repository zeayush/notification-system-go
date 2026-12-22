package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/dispatch"
	"github.com/zeayush/notification-system-go/internal/domain"
)

const sendBody = `{
  "idempotency_key": "k1",
  "kind": "booking_confirmed",
  "channels": ["email", "whatsapp"],
  "to": {"user_id": "guest_42", "name": " Asha ", "email": " asha@example.com ", "phone": "+919812345678"},
  "data": {"reservation_id": "R1", "amount_paise": 845000},
  "send_at": "2027-01-24T10:00:00+05:30"
}`

func TestSendRoute_PassesTheStoredBodyThrough(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// Odd spacing on purpose: the handler must write these bytes, not re-encode them.
	body := `{"id":"n1",  "deliveries":[]}`
	h.dispatch.result = dispatch.Result{Body: []byte(body)}

	rec := h.do(t, http.MethodPost, "/v1/notifications", h.sendKey, sendBody)
	if rec.Code != http.StatusAccepted || rec.Body.String() != body {
		t.Fatalf("got %d %s; want 202 and the body unchanged", rec.Code, rec.Body)
	}
	if rec.Header().Get(headerReplayed) != "" || rec.Header().Get(headerQueue) != "" {
		t.Errorf("unexpected headers %v", rec.Header())
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}

	if len(h.dispatch.cmds) != 1 || h.dispatch.clients[0] != h.sendClient {
		t.Fatalf("dispatch got %d commands for %v; want 1 for the send client", len(h.dispatch.cmds), h.dispatch.clients)
	}
	cmd := h.dispatch.cmds[0]
	if cmd.IdempotencyKey != "k1" || cmd.TemplateKey != "booking_confirmed" || cmd.Priority != domain.PriorityHigh {
		t.Errorf("cmd = %+v", cmd)
	}
	if cmd.To.Name != "Asha" || cmd.To.Email != "asha@example.com" {
		t.Errorf("recipient not trimmed: %+v", cmd.To)
	}
	if len(cmd.Channels) != 2 || cmd.Channels[1] != domain.ChannelWhatsApp {
		t.Errorf("channels = %v", cmd.Channels)
	}
	if n, ok := cmd.Data["amount_paise"].(json.Number); !ok || n.String() != "845000" {
		t.Errorf("amount_paise = %#v; want json.Number 845000", cmd.Data["amount_paise"])
	}
	if cmd.SendAt == nil || !cmd.SendAt.Equal(time.Date(2027, 1, 24, 4, 30, 0, 0, time.UTC)) {
		t.Errorf("send_at = %v", cmd.SendAt)
	}
}

func TestSendRoute_ReplayAndDeferredHeaders(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.dispatch.result = dispatch.Result{Body: []byte(`{"id":"n1"}`), Replayed: true}
	rec := h.do(t, http.MethodPost, "/v1/notifications", h.sendKey, sendBody)
	if rec.Code != http.StatusOK || rec.Header().Get(headerReplayed) != "true" || rec.Body.String() != `{"id":"n1"}` {
		t.Fatalf("replay: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}

	h.dispatch.result = dispatch.Result{Body: []byte(`{"id":"n2"}`), Deferred: true}
	rec = h.do(t, http.MethodPost, "/v1/notifications", h.sendKey, sendBody)
	if rec.Code != http.StatusAccepted || rec.Header().Get(headerQueue) != "deferred" {
		t.Fatalf("deferred: %d %v", rec.Code, rec.Header())
	}
}

func TestSendRoute_BadRequests(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, body string
		header     string
	}{
		{"unknown field", `{"idempotency_key":"k","kind":"booking_confirmed","to":{"user_id":"u"},"colour":"red"}`, ""},
		{"unknown recipient field", `{"idempotency_key":"k","kind":"booking_confirmed","to":{"user_id":"u","fax":"1"}}`, ""},
		{"bad channel", `{"idempotency_key":"k","kind":"booking_confirmed","channels":["fax"],"to":{"user_id":"u"}}`, ""},
		{"bad priority", `{"idempotency_key":"k","kind":"booking_confirmed","priority":"urgent","to":{"user_id":"u"}}`, ""},
		{"data not an object", `{"idempotency_key":"k","kind":"booking_confirmed","to":{"user_id":"u"},"data":[1,2]}`, ""},
		{"data a string", `{"idempotency_key":"k","kind":"booking_confirmed","to":{"user_id":"u"},"data":"x"}`, ""},
		{"header and body keys differ", `{"idempotency_key":"k","kind":"booking_confirmed","to":{"user_id":"u"}}`, "other"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/notifications", strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+h.sendKey)
			if tc.header != "" {
				req.Header.Set(headerIdempotencyKey, tc.header)
			}
			rec := serve(h, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status %d: %s; want 400", rec.Code, rec.Body)
			}
			if len(h.dispatch.cmds) != 0 {
				t.Error("dispatch was called for a malformed request")
			}
		})
	}
}

func TestToCommand_KeyFromHeaderAndDefaults(t *testing.T) {
	t.Parallel()
	var req sendRequest
	if err := json.Unmarshal([]byte(`{"kind":"booking_confirmed","to":{"user_id":"u"},"data":null}`), &req); err != nil {
		t.Fatal(err)
	}
	cmd, err := req.toCommand("from-header")
	if err != nil {
		t.Fatal(err)
	}
	if cmd.IdempotencyKey != "from-header" || cmd.Channels != nil || cmd.Data != nil || cmd.Priority != domain.PriorityHigh {
		t.Errorf("cmd = %+v; want the header key, nil channels (defaults), no data, high", cmd)
	}

	req.IdempotencyKey = "same"
	if cmd, err = req.toCommand("same"); err != nil || cmd.IdempotencyKey != "same" {
		t.Errorf("matching header and body: %v, %q", err, cmd.IdempotencyKey)
	}
}

func TestSendRoute_ErrorMapping(t *testing.T) {
	t.Parallel()
	tests := []struct {
		err    error
		status int
		code   string
	}{
		{domain.ErrIdempotencyKeyReused, http.StatusUnprocessableEntity, "idempotency_key_reused"},
		{domain.NewTemplateDataError([]string{"check_in"}), http.StatusUnprocessableEntity, "template_data_invalid"},
		{&domain.InvalidRecipientError{Field: "to.email", Msg: "bad"}, http.StatusUnprocessableEntity, "invalid_recipient"},
		{domain.ErrTemplateNotFound, http.StatusNotFound, "template_not_found"},
		{domain.ErrUnavailable, http.StatusServiceUnavailable, "unavailable"},
	}
	for _, tc := range tests {
		h := newHarness(t)
		h.dispatch.err = tc.err
		rec := h.do(t, http.MethodPost, "/v1/notifications", h.sendKey, sendBody)
		if rec.Code != tc.status || errorCode(t, rec.Body.Bytes()) != tc.code {
			t.Errorf("%v: %d %s; want %d %s", tc.err, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
}

func TestEncodeAccepted(t *testing.T) {
	t.Parallel()
	id := uuid.MustParse("0193f1c3-0000-7000-8000-000000000001")
	e := uuid.MustParse("0193f1c3-0000-7000-8000-000000000002")
	w := uuid.MustParse("0193f1c3-0000-7000-8000-000000000003")
	body, err := EncodeAccepted(dispatch.Accepted{ID: id, Deliveries: []dispatch.AcceptedDelivery{
		{Channel: domain.ChannelEmail, ID: e, Status: domain.StatusPending},
		{Channel: domain.ChannelWhatsApp, ID: w, Status: domain.StatusSkipped, Reason: domain.SkipUnsupportedChannel},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"` + id.String() + `","deliveries":[` +
		`{"channel":"email","id":"` + e.String() + `","status":"PENDING"},` +
		`{"channel":"whatsapp","id":"` + w.String() + `","status":"SKIPPED","reason":"unsupported_channel"}]}`
	if string(body) != want {
		t.Errorf("body\n got %s\nwant %s", body, want)
	}
}

func timelineFixture(owner uuid.UUID) (domain.Notification, []domain.DeliveryView) {
	now := time.Date(2027, 1, 24, 10, 0, 0, 0, time.UTC)
	n := domain.Notification{
		ID: uuid.Must(uuid.NewV7()), ClientID: owner, Type: domain.NotificationTransactional,
		TemplateKey: "booking_confirmed", TemplateVersion: 3, Category: "transactional",
		Priority: domain.PriorityHigh, Status: domain.NotificationDispatched, CreatedAt: now,
	}
	views := []domain.DeliveryView{{
		Delivery: domain.Delivery{
			ID: uuid.Must(uuid.NewV7()), NotificationID: n.ID, UserID: "guest_42", Channel: domain.ChannelEmail,
			Status: domain.StatusDelivered, Address: "asha@example.com", Attempts: 1, MaxAttempts: 8, CreatedAt: now,
		},
		Provider: "sink", UpdatedAt: now.Add(time.Second),
		Events: []domain.Event{
			{Type: domain.EventSent, Provider: "sink", At: now},
			{Type: domain.EventDelivered, Provider: "sink", At: now.Add(time.Second)},
		},
	}}
	return n, views
}

func TestGetNotificationRoute(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.notifications.n, h.notifications.views = timelineFixture(h.sendClient)
	path := "/v1/notifications/" + h.notifications.n.ID.String()

	rec := h.do(t, http.MethodGet, path, h.sendKey, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var resp notificationResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Kind != "booking_confirmed" || resp.TemplateVersion != 3 || len(resp.Deliveries) != 1 {
		t.Fatalf("resp = %+v", resp)
	}
	d := resp.Deliveries[0]
	if strings.Contains(d.Address, "asha@") || d.Address == "" {
		t.Errorf("address = %q; want masked", d.Address)
	}
	if len(d.Events) != 2 || d.Events[1].Type != "delivered" || d.Provider != "sink" || d.NextAttemptAt != nil {
		t.Errorf("delivery = %+v", d)
	}
}

func TestGetNotificationRoute_TenancyAndBroadcasts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.notifications.n, h.notifications.views = timelineFixture(uuid.Must(uuid.NewV7())) // another client's
	path := "/v1/notifications/" + h.notifications.n.ID.String()

	if rec := h.do(t, http.MethodGet, path, h.sendKey, ""); rec.Code != http.StatusNotFound {
		t.Errorf("another client's notification: %d; want 404 (A13)", rec.Code)
	}
	if rec := h.do(t, http.MethodGet, path, h.adminKey, ""); rec.Code != http.StatusOK {
		t.Errorf("admin: %d; want 200", rec.Code)
	}
	if rec := h.do(t, http.MethodGet, "/v1/notifications/not-a-uuid", h.sendKey, ""); rec.Code != http.StatusNotFound {
		t.Errorf("malformed id: %d; want 404", rec.Code)
	}

	h.notifications.n.Type = domain.NotificationBroadcast
	rec := h.do(t, http.MethodGet, path, h.adminKey, "")
	if rec.Code != http.StatusConflict || errorCode(t, rec.Body.Bytes()) != "use_broadcast_endpoint" {
		t.Errorf("broadcast: %d %s; want 409 use_broadcast_endpoint", rec.Code, rec.Body)
	}
}

func TestUserDeliveriesRoute(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	base := time.Date(2027, 1, 24, 10, 0, 0, 123456000, time.UTC)
	for i := range 3 {
		h.notifications.history = append(h.notifications.history, domain.Delivery{
			ID: uuid.Must(uuid.NewV7()), NotificationID: uuid.Must(uuid.NewV7()), UserID: "guest_42",
			Channel: domain.ChannelSMS, Status: domain.StatusSent, Address: "+919812345678",
			CreatedAt: base.Add(-time.Duration(i) * time.Minute),
		})
	}

	rec := h.do(t, http.MethodGet, "/v1/users/guest_42/deliveries?limit=2", h.sendKey, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var page deliveriesPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Deliveries) != 2 || page.NextCursor == "" {
		t.Fatalf("page = %+v; want 2 and a cursor", page)
	}
	if h.notifications.lastClient == nil || *h.notifications.lastClient != h.sendClient || h.notifications.lastLimit != 2 {
		t.Errorf("store called with client %v, limit %d", h.notifications.lastClient, h.notifications.lastLimit)
	}
	if a := page.Deliveries[0].Address; strings.Contains(a, "98123456") {
		t.Errorf("address = %q; want masked", a)
	}

	// The cursor round-trips to the last row's position, exactly.
	rec = h.do(t, http.MethodGet, "/v1/users/guest_42/deliveries?before="+page.NextCursor, h.adminKey, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	last := h.notifications.history[1]
	if b := h.notifications.lastBefore; b == nil || b.ID != last.ID || !b.CreatedAt.Equal(last.CreatedAt) {
		t.Errorf("cursor decoded to %+v; want %v %v", b, last.CreatedAt, last.ID)
	}
	if h.notifications.lastClient != nil || h.notifications.lastLimit != defaultDeliveriesPage {
		t.Errorf("admin: client %v, limit %d; want nil, %d", h.notifications.lastClient, h.notifications.lastLimit, defaultDeliveriesPage)
	}

	for _, q := range []string{"limit=0", "limit=201", "limit=x", "before=!!", "before=" + base64.RawURLEncoding.EncodeToString([]byte("nope"))} {
		if rec := h.do(t, http.MethodGet, "/v1/users/guest_42/deliveries?"+q, h.sendKey, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d; want 400", q, rec.Code)
		}
	}
}

func TestClientFromWithoutAuthIsAnError(t *testing.T) {
	t.Parallel()
	if _, err := clientFrom(t.Context()); err == nil || errors.Is(err, errUnauthorized) {
		t.Fatalf("err = %v; want an internal error", err)
	}
}
