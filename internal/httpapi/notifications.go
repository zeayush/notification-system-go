package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/dispatch"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
)

// Response headers of the send endpoint.
const (
	headerIdempotencyKey = "Idempotency-Key"
	headerReplayed       = "Idempotent-Replayed"
	// headerQueue is "deferred" when Redis was down at accept time. A header,
	// not a body field, so a later replay can return the stored body unchanged
	// (A8).
	headerQueue = "Notification-Queue"
)

// Delivery history paging.
const (
	defaultDeliveriesPage = 50
	maxDeliveriesPage     = 200 // = postgres.MaxUserDeliveriesPage
)

// --- DTOs ---------------------------------------------------------------------

type sendRequest struct {
	IdempotencyKey string       `json:"idempotency_key"`
	Kind           string       `json:"kind"` // the template key, in the hotel's naming
	Channels       []string     `json:"channels"`
	To             recipientDTO `json:"to"`
	// Data is decoded separately (toCommand), so a non-object gets a clear
	// message and numbers stay json.Number.
	Data      json.RawMessage `json:"data"`
	Priority  string          `json:"priority"`
	SendAt    *time.Time      `json:"send_at"`
	ExpiresAt *time.Time      `json:"expires_at"`
}

type recipientDTO struct {
	UserID string `json:"user_id"`
	Name   string `json:"name"`
	Email  string `json:"email"`
	Phone  string `json:"phone"`
	Locale string `json:"locale"`
}

// toCommand converts the DTO. headerKey is the Idempotency-Key header: the
// key is a body field (PLAN §15), and the header is accepted too because it is
// the common convention; if both are given they must agree. Business rules are
// checked by dispatch (SendCommand.Validate), not here.
func (req sendRequest) toCommand(headerKey string) (dispatch.SendCommand, error) {
	key := req.IdempotencyKey
	switch {
	case key == "":
		key = headerKey
	case headerKey != "" && headerKey != key:
		return dispatch.SendCommand{}, &domain.ValidationError{
			Field: "idempotency_key", Msg: "the Idempotency-Key header and the body field differ",
		}
	}

	channels, err := parseChannels(req.Channels)
	if err != nil {
		return dispatch.SendCommand{}, err
	}
	priority, err := domain.ParsePriority(req.Priority)
	if err != nil {
		return dispatch.SendCommand{}, err
	}
	data, err := decodeData(req.Data)
	if err != nil {
		return dispatch.SendCommand{}, err
	}
	return dispatch.SendCommand{
		IdempotencyKey: key,
		TemplateKey:    req.Kind,
		Channels:       channels,
		To: dispatch.Recipient{
			UserID: req.To.UserID,
			Name:   strings.TrimSpace(req.To.Name),
			Email:  strings.TrimSpace(req.To.Email),
			Phone:  strings.TrimSpace(req.To.Phone),
			Locale: strings.TrimSpace(req.To.Locale),
		},
		Data:      data,
		Priority:  priority,
		SendAt:    req.SendAt,
		ExpiresAt: req.ExpiresAt,
	}, nil
}

// parseChannels parses requested channel names; nil (absent) stays nil, which
// means the template's defaults.
func parseChannels(names []string) ([]domain.Channel, error) {
	if names == nil {
		return nil, nil
	}
	channels := make([]domain.Channel, len(names))
	for i, name := range names {
		ch, err := domain.ParseChannel(name)
		if err != nil {
			return nil, err
		}
		channels[i] = ch
	}
	return channels, nil
}

// decodeData decodes the template data: absent or null is no data; anything
// but an object is a 400. Numbers decode as json.Number (see decodeStrict).
func decodeData(raw json.RawMessage) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] != '{' {
		return nil, &domain.ValidationError{Field: "data", Msg: "must be a JSON object"}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var data map[string]any
	if err := dec.Decode(&data); err != nil { // already well-formed: decodeStrict parsed it
		return nil, &domain.ValidationError{Field: "data", Msg: "must be a JSON object"}
	}
	return data, nil
}

// acceptedResponse is the 202 body (PLAN §15 send example). Its bytes are
// stored and replayed unchanged, so changing this shape changes what replays
// of new requests look like, never old ones.
type acceptedResponse struct {
	ID         string                     `json:"id"`
	Deliveries []acceptedDeliveryResponse `json:"deliveries"`
}

type acceptedDeliveryResponse struct {
	Channel string `json:"channel"`
	ID      string `json:"id"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
}

// EncodeAccepted renders the 202 body. cmd/api passes it to dispatch
// (dispatch.Config.Encode), which stores the bytes for replay (A8): the wire
// shape lives in this package, the decision of when to store it in dispatch.
func EncodeAccepted(a dispatch.Accepted) ([]byte, error) {
	resp := acceptedResponse{ID: a.ID.String(), Deliveries: make([]acceptedDeliveryResponse, len(a.Deliveries))}
	for i, d := range a.Deliveries {
		resp.Deliveries[i] = acceptedDeliveryResponse{
			Channel: string(d.Channel), ID: d.ID.String(), Status: string(d.Status), Reason: string(d.Reason),
		}
	}
	return json.Marshal(resp)
}

type notificationResponse struct {
	ID              string             `json:"id"`
	Kind            string             `json:"kind"`
	TemplateVersion int                `json:"template_version"`
	Category        string             `json:"category"`
	Priority        string             `json:"priority"`
	Status          string             `json:"status"`
	Channels        []string           `json:"channels,omitempty"` // omitted: the template's defaults
	SendAt          *time.Time         `json:"send_at,omitempty"`
	ExpiresAt       *time.Time         `json:"expires_at,omitempty"`
	CreatedAt       time.Time          `json:"created_at"`
	Deliveries      []deliveryResponse `json:"deliveries"`
}

type deliveryResponse struct {
	ID             string          `json:"id"`
	NotificationID string          `json:"notification_id,omitempty"`
	UserID         string          `json:"user_id"`
	Channel        string          `json:"channel"`
	Status         string          `json:"status"`
	Reason         string          `json:"reason,omitempty"`
	Address        string          `json:"address,omitempty"` // masked
	Attempts       int             `json:"attempts"`
	MaxAttempts    int             `json:"max_attempts"`
	NextAttemptAt  *time.Time      `json:"next_attempt_at,omitempty"` // queued states only
	Provider       string          `json:"provider,omitempty"`
	LastError      string          `json:"last_error,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      *time.Time      `json:"updated_at,omitempty"`
	Events         []eventResponse `json:"events,omitempty"`
}

type eventResponse struct {
	Type     string         `json:"type"`
	Provider string         `json:"provider,omitempty"`
	Meta     map[string]any `json:"meta,omitempty"`
	At       time.Time      `json:"at"`
}

type deliveriesPage struct {
	Deliveries []deliveryResponse `json:"deliveries"`
	// NextCursor is set when there may be more: pass it as ?before=.
	NextCursor string `json:"next_cursor,omitempty"`
}

func toDeliveryResponse(d domain.Delivery) deliveryResponse {
	resp := deliveryResponse{
		ID:          d.ID.String(),
		UserID:      d.UserID,
		Channel:     string(d.Channel),
		Status:      string(d.Status),
		Reason:      string(d.SkipReason),
		Address:     maskAddress(d.Channel, d.Address),
		Attempts:    d.Attempts,
		MaxAttempts: d.MaxAttempts,
		CreatedAt:   d.CreatedAt,
	}
	if d.Status.Active() {
		resp.NextAttemptAt = &d.NextAttemptAt
	}
	return resp
}

// maskAddress hides most of an address. The caller knows the full address
// (it sent it), but these responses end up in dashboards and support tickets.
func maskAddress(ch domain.Channel, addr string) string {
	if addr == "" {
		return ""
	}
	switch ch {
	case domain.ChannelEmail:
		return logging.MaskEmail(addr)
	case domain.ChannelSMS:
		return logging.MaskPhone(addr)
	case domain.ChannelPush, domain.ChannelWhatsApp:
	}
	return "" // push has no address; never echo an unknown kind
}

func toNotificationResponse(n domain.Notification, views []domain.DeliveryView) notificationResponse {
	resp := notificationResponse{
		ID:              n.ID.String(),
		Kind:            n.TemplateKey,
		TemplateVersion: n.TemplateVersion,
		Category:        n.Category,
		Priority:        string(n.Priority),
		Status:          string(n.Status),
		SendAt:          n.SendAt,
		ExpiresAt:       n.ExpiresAt,
		CreatedAt:       n.CreatedAt,
		Deliveries:      make([]deliveryResponse, len(views)),
	}
	for _, ch := range n.Channels {
		resp.Channels = append(resp.Channels, string(ch))
	}
	for i, v := range views {
		d := toDeliveryResponse(v.Delivery)
		d.Provider = v.Provider
		d.LastError = v.LastError // scrubbed by the writer before it was stored
		d.UpdatedAt = &views[i].UpdatedAt
		d.Events = make([]eventResponse, len(v.Events))
		for j, e := range v.Events {
			d.Events[j] = eventResponse{Type: string(e.Type), Provider: e.Provider, Meta: e.Meta, At: e.At}
		}
		resp.Deliveries[i] = d
	}
	return resp
}

// A cursor is base64url("<created_at in µs>_<id>"): opaque to clients, exact
// for Postgres timestamps (microsecond precision).
func encodeCursor(c domain.DeliveryCursor) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(c.CreatedAt.UnixMicro(), 10) + "_" + c.ID.String()))
}

func decodeCursor(s string) (*domain.DeliveryCursor, error) {
	bad := &domain.ValidationError{Field: "before", Msg: "not a cursor from next_cursor"}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, bad
	}
	micros, id, ok := strings.Cut(string(raw), "_")
	if !ok {
		return nil, bad
	}
	us, err := strconv.ParseInt(micros, 10, 64)
	if err != nil {
		return nil, bad
	}
	uid, err := uuid.Parse(id)
	if err != nil {
		return nil, bad
	}
	return &domain.DeliveryCursor{CreatedAt: time.UnixMicro(us).UTC(), ID: uid}, nil
}

// --- handlers -------------------------------------------------------------------

// sendNotification accepts a transactional send: 202 with the per-channel
// outcome, or 200 with Idempotent-Replayed: true and the original body.
func (h *handlers) sendNotification(w http.ResponseWriter, r *http.Request) {
	c, err := clientFrom(r.Context())
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	var req sendRequest
	if err := decodeStrict(r, &req); err != nil {
		h.errs.write(w, r, err)
		return
	}
	cmd, err := req.toCommand(r.Header.Get(headerIdempotencyKey))
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	res, err := h.dispatch.Send(r.Context(), c.ID, cmd)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	status := http.StatusAccepted
	if res.Replayed {
		status = http.StatusOK
		w.Header().Set(headerReplayed, "true")
	}
	if res.Deferred {
		w.Header().Set(headerQueue, "deferred")
	}
	writeRawJSON(w, status, res.Body)
}

// getNotification returns a transactional notification with each delivery's
// event timeline. Another client's notification is 404 (A13).
func (h *handlers) getNotification(w http.ResponseWriter, r *http.Request) {
	c, err := clientFrom(r.Context())
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		h.errs.write(w, r, domain.ErrNotFound) // no such notification, whatever the reason
		return
	}
	n, err := h.notifications.GetNotification(r.Context(), id, tenancy(c))
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	if n.Type == domain.NotificationBroadcast {
		h.errs.write(w, r, errUseBroadcastEndpoint)
		return
	}
	views, err := h.notifications.NotificationTimeline(r.Context(), id)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toNotificationResponse(n, views))
}

// userDeliveries pages through a user's delivery history, newest first:
// ?limit=1..200 (default 50) and ?before=<next_cursor>. Only the calling
// client's deliveries are listed (A13).
func (h *handlers) userDeliveries(w http.ResponseWriter, r *http.Request) {
	c, err := clientFrom(r.Context())
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	uid, err := userID(r)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	q := r.URL.Query()
	limit := defaultDeliveriesPage
	if s := q.Get("limit"); s != "" {
		if limit, err = strconv.Atoi(s); err != nil || limit < 1 || limit > maxDeliveriesPage {
			h.errs.write(w, r, &domain.ValidationError{Field: "limit", Msg: "must be 1–200"})
			return
		}
	}
	var before *domain.DeliveryCursor
	if s := q.Get("before"); s != "" {
		if before, err = decodeCursor(s); err != nil {
			h.errs.write(w, r, err)
			return
		}
	}

	ds, err := h.notifications.UserDeliveries(r.Context(), uid, tenancy(c), before, limit)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	page := deliveriesPage{Deliveries: make([]deliveryResponse, len(ds))}
	for i, d := range ds {
		page.Deliveries[i] = toDeliveryResponse(d)
		page.Deliveries[i].NotificationID = d.NotificationID.String()
	}
	if len(ds) == limit {
		last := ds[len(ds)-1]
		page.NextCursor = encodeCursor(domain.DeliveryCursor{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	writeJSON(w, http.StatusOK, page)
}
