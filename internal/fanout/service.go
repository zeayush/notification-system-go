package fanout

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/dispatch"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
)

// Accepted is the 202 body of a broadcast: its ID and status, nothing that
// depends on the audience.
type Accepted struct {
	ID     uuid.UUID
	Status domain.NotificationStatus
}

// Config tunes the API side.
type Config struct {
	MaxSendAt time.Duration
	// Encode renders the 202 body; the HTTP layer owns the JSON shape, and the
	// bytes are stored and replayed unchanged (A8).
	Encode func(Accepted) ([]byte, error)
}

// Service accepts broadcasts and answers progress and cancel requests.
type Service struct {
	store   Store
	catalog Catalog
	clock   clock.Clock
	ids     ids.Gen
	metrics *Metrics
	cfg     Config
}

// New returns a Service. It panics on a nil dependency or an invalid config.
func New(st Store, cat Catalog, c clock.Clock, gen ids.Gen, m *Metrics, cfg Config) *Service {
	if st == nil || cat == nil || c == nil || gen == nil || m == nil || cfg.Encode == nil {
		panic("fanout.New: nil dependency")
	}
	if cfg.MaxSendAt <= 0 {
		panic("fanout.New: MaxSendAt is required")
	}
	return &Service{store: st, catalog: cat, clock: c, ids: gen, metrics: m, cfg: cfg}
}

// Create accepts a broadcast: one ACCEPTED row, priority bulk, and no user
// touched, so the latency doesn't depend on the audience's size. The planner
// takes it from there once send_at (if any) has come.
//
// The order follows dispatch.Service.Send: validation, the idempotency fast
// path, then time and template rules. Required variables are checked against
// data only; .user is filled per recipient. Errors are domain errors.
func (s *Service) Create(ctx context.Context, clientID uuid.UUID, cmd BroadcastCommand) (dispatch.Result, error) {
	if err := cmd.Validate(); err != nil {
		return dispatch.Result{}, err
	}
	hash := cmd.Hash()

	rec, found, err := s.store.FindByIdempotencyKey(ctx, clientID, cmd.IdempotencyKey)
	if err != nil {
		return dispatch.Result{}, fmt.Errorf("broadcast: %w", err)
	}
	if found {
		return s.replay(rec, hash)
	}

	if cmd.SendAt != nil && cmd.SendAt.After(s.clock.Now().Add(s.cfg.MaxSendAt)) {
		return dispatch.Result{}, &domain.ValidationError{
			Field: "send_at",
			Msg:   fmt.Sprintf("at most %d days ahead", int(s.cfg.MaxSendAt/(24*time.Hour))),
		}
	}
	meta, err := s.catalog.Meta(ctx, cmd.TemplateKey)
	if err != nil {
		return dispatch.Result{}, fmt.Errorf("broadcast: %w", err)
	}
	channels := cmd.Channels
	if channels == nil {
		channels = meta.DefaultChannels
	}
	if missing := dispatch.MissingVars(meta, channels, cmd.Data); len(missing) > 0 {
		return dispatch.Result{}, domain.NewTemplateDataError(missing)
	}

	audience := cmd.Audience
	n := &domain.Notification{
		ID:              s.ids.New(),
		ClientID:        clientID,
		Type:            domain.NotificationBroadcast,
		IdempotencyKey:  cmd.IdempotencyKey,
		RequestHash:     hash,
		TemplateKey:     meta.Key,
		TemplateVersion: meta.ActiveVersion, // pinned for every chunk
		Category:        meta.Category.Name,
		Priority:        domain.PriorityBulk,
		Channels:        cmd.Channels,
		Data:            cmd.Data,
		Audience:        &audience,
		Status:          domain.NotificationAccepted,
		SendAt:          cmd.SendAt,
	}
	body, err := s.cfg.Encode(Accepted{ID: n.ID, Status: n.Status})
	if err != nil {
		return dispatch.Result{}, fmt.Errorf("encode response: %w", err)
	}
	inserted, existing, err := s.store.CreateBroadcast(ctx, n, body)
	if err != nil {
		return dispatch.Result{}, fmt.Errorf("broadcast: %w", err)
	}
	if !inserted {
		return s.replay(existing, hash)
	}
	s.metrics.accepted.Inc()
	return dispatch.Result{Body: body}, nil
}

// replay is dispatch's rule: same request → the stored body; another request
// with the key → ErrIdempotencyKeyReused; body cleared by retention →
// ErrIdempotencyWindowExpired.
func (s *Service) replay(rec domain.IdempotencyRecord, hash [32]byte) (dispatch.Result, error) {
	if rec.RequestHash != hash {
		return dispatch.Result{}, domain.ErrIdempotencyKeyReused
	}
	if len(rec.Response) == 0 {
		return dispatch.Result{}, domain.ErrIdempotencyWindowExpired
	}
	return dispatch.Result{Body: rec.Response, Replayed: true}, nil
}

// Progress returns the broadcast's status and counts. clientID nil is an
// admin. Errors: domain.ErrNotFound (also another client's broadcast, A13).
func (s *Service) Progress(ctx context.Context, id uuid.UUID, clientID *uuid.UUID) (domain.BroadcastProgress, error) {
	p, err := s.store.Progress(ctx, id, clientID)
	if err != nil {
		return domain.BroadcastProgress{}, fmt.Errorf("broadcast progress: %w", err)
	}
	return p, nil
}

// Cancel asks for the broadcast to be cancelled and returns at once
// (CANCELLING): cancelling a million rows takes longer than a request should
// hold, so the finaliser does it in batches. Deliveries already SENDING
// finish. Errors: domain.ErrNotFound; domain.ErrConflict once it is COMPLETED
// or CANCELLED.
func (s *Service) Cancel(ctx context.Context, id uuid.UUID) (domain.NotificationStatus, error) {
	st, err := s.store.RequestCancel(ctx, id)
	if err != nil {
		return st, fmt.Errorf("cancel broadcast: %w", err)
	}
	return st, nil
}
