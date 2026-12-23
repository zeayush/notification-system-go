package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/fanout"
)

// broadcasts serves /v1/broadcasts (PLAN §9, §15).
type broadcasts struct {
	svc  Broadcaster
	errs *errorWriter
}

type broadcastRequest struct {
	IdempotencyKey string      `json:"idempotency_key"`
	Kind           string      `json:"kind"`
	Channels       []string    `json:"channels"`
	Audience       audienceDTO `json:"audience"`
	// Data is the same for every recipient; decoded as for a send.
	Data   json.RawMessage `json:"data"`
	SendAt *time.Time      `json:"send_at"`
}

// audienceDTO: exactly one of the three. A broadcast goes to the audience as
// it is when the broadcast is planned (at send_at, or at once); users created
// later are not included.
type audienceDTO struct {
	All     bool              `json:"all"`
	Attrs   map[string]string `json:"attrs"`
	UserIDs []string          `json:"user_ids"`
}

func (req broadcastRequest) toCommand(headerKey string) (fanout.BroadcastCommand, error) {
	key := req.IdempotencyKey
	switch {
	case key == "":
		key = headerKey
	case headerKey != "" && headerKey != key:
		return fanout.BroadcastCommand{}, &domain.ValidationError{
			Field: "idempotency_key", Msg: "the Idempotency-Key header and the body field differ",
		}
	}
	channels, err := parseChannels(req.Channels)
	if err != nil {
		return fanout.BroadcastCommand{}, err
	}
	data, err := decodeData(req.Data)
	if err != nil {
		return fanout.BroadcastCommand{}, err
	}
	return fanout.BroadcastCommand{
		IdempotencyKey: key,
		TemplateKey:    req.Kind,
		Channels:       channels,
		Audience:       domain.Audience{All: req.Audience.All, Attrs: req.Audience.Attrs, UserIDs: req.Audience.UserIDs},
		Data:           data,
		SendAt:         req.SendAt,
	}, nil
}

type broadcastAcceptedResponse struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// EncodeBroadcastAccepted renders the 202 body of POST /v1/broadcasts. cmd/api
// passes it to fanout (fanout.Config.Encode), which stores it for replay (A8).
func EncodeBroadcastAccepted(a fanout.Accepted) ([]byte, error) {
	return json.Marshal(broadcastAcceptedResponse{ID: a.ID.String(), Status: string(a.Status)})
}

type broadcastResponse struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	ChunksTotal int    `json:"chunks_total"`
	ChunksDone  int    `json:"chunks_done"`
	// Deliveries counts the broadcast's deliveries by status.
	Deliveries map[string]int64 `json:"deliveries"`
	CreatedAt  time.Time        `json:"created_at"`
}

// create serves POST /v1/broadcasts: 202 {id, status: ACCEPTED} at once,
// whatever the audience's size, or 200 with Idempotent-Replayed on a retry.
func (b *broadcasts) create(w http.ResponseWriter, r *http.Request) {
	c, err := clientFrom(r.Context())
	if err != nil {
		b.errs.write(w, r, err)
		return
	}
	var req broadcastRequest
	if err := decodeStrict(r, &req); err != nil {
		b.errs.write(w, r, err)
		return
	}
	cmd, err := req.toCommand(r.Header.Get(headerIdempotencyKey))
	if err != nil {
		b.errs.write(w, r, err)
		return
	}
	res, err := b.svc.Create(r.Context(), c.ID, cmd)
	if err != nil {
		b.errs.write(w, r, err)
		return
	}
	status := http.StatusAccepted
	if res.Replayed {
		status = http.StatusOK
		w.Header().Set(headerReplayed, "true")
	}
	writeRawJSON(w, status, res.Body)
}

// progress serves GET /v1/broadcasts/{id}. Another client's broadcast is 404
// (A13).
func (b *broadcasts) progress(w http.ResponseWriter, r *http.Request) {
	c, err := clientFrom(r.Context())
	if err != nil {
		b.errs.write(w, r, err)
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		b.errs.write(w, r, domain.ErrNotFound)
		return
	}
	p, err := b.svc.Progress(r.Context(), id, tenancy(c))
	if err != nil {
		b.errs.write(w, r, err)
		return
	}
	resp := broadcastResponse{
		ID:          id.String(),
		Status:      string(p.Status),
		ChunksTotal: p.ChunksTotal,
		ChunksDone:  p.ChunksDone,
		Deliveries:  make(map[string]int64, len(p.ByStatus)),
		CreatedAt:   p.CreatedAt,
	}
	for st, n := range p.ByStatus {
		resp.Deliveries[string(st)] = n
	}
	writeJSON(w, http.StatusOK, resp)
}

// cancel serves POST /v1/broadcasts/{id}/cancel: 202 CANCELLING, and the
// finaliser cancels the unsent deliveries in batches; 409 once the broadcast
// is COMPLETED or CANCELLED. Deliveries already being sent finish.
func (b *broadcasts) cancel(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		b.errs.write(w, r, domain.ErrNotFound)
		return
	}
	st, err := b.svc.Cancel(r.Context(), id)
	if err != nil {
		b.errs.write(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, broadcastAcceptedResponse{ID: id.String(), Status: string(st)})
}
