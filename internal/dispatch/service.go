package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/phone"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/prefs"
)

// DefaultMaxSendAt is how far ahead send_at may be.
const DefaultMaxSendAt = 30 * 24 * time.Hour

// enqueueTimeout bounds the post-commit Redis writes. Past it the request
// still succeeds (deferred) and the sweeper enqueues.
const enqueueTimeout = 2 * time.Second

// Config tunes the send path.
type Config struct {
	// Horizon: deliveries due further ahead are SCHEDULED, not queued.
	Horizon     time.Duration
	MaxAttempts map[domain.Channel]int
	MaxSendAt   time.Duration
	// PhoneRegion is the region of numbers without a country code ("IN").
	PhoneRegion string
	// Encode renders the accepted response body. It is supplied by the HTTP
	// layer, which owns the JSON shape (PLAN §24.1 rule 6); the bytes are
	// stored and replayed unchanged (A8).
	Encode func(Accepted) ([]byte, error)
}

// Accepted is what a send produced: the notification and one delivery per
// distinct channel, in request order.
type Accepted struct {
	ID         uuid.UUID
	Deliveries []AcceptedDelivery
}

// AcceptedDelivery is one channel's outcome at accept time.
type AcceptedDelivery struct {
	Channel domain.Channel
	ID      uuid.UUID
	Status  domain.Status     // PENDING, SCHEDULED or SKIPPED
	Reason  domain.SkipReason // set when SKIPPED
}

// Result is the answer to a send. Body is the same bytes for the original and
// for every replay (A8).
type Result struct {
	Body []byte
	// Replayed: the body is the stored response of an earlier request with the
	// same key (HTTP 200, not 202).
	Replayed bool
	// Deferred: committed, but Redis was unavailable; the sweeper enqueues.
	// It goes in a header, not the body, so a replay can stay identical.
	Deferred bool
}

// Service accepts transactional sends.
type Service struct {
	runTx   TxRunner
	store   Store
	queue   Enqueuer
	catalog Catalog
	clock   clock.Clock
	ids     ids.Gen
	log     *slog.Logger
	metrics *Metrics
	cfg     Config
}

// New returns a Service. It panics on a nil dependency or an invalid config:
// both are wiring bugs.
func New(runTx TxRunner, st Store, q Enqueuer, cat Catalog, c clock.Clock, gen ids.Gen,
	log *slog.Logger, m *Metrics, cfg Config,
) *Service {
	if runTx == nil || st == nil || q == nil || cat == nil || c == nil || gen == nil || log == nil || m == nil ||
		cfg.Encode == nil {
		panic("dispatch.New: nil dependency")
	}
	if cfg.Horizon <= 0 || cfg.MaxSendAt <= 0 || cfg.PhoneRegion == "" {
		panic("dispatch.New: Horizon, MaxSendAt and PhoneRegion are required")
	}
	return &Service{runTx: runTx, store: st, queue: q, catalog: cat, clock: c, ids: gen, log: log, metrics: m, cfg: cfg}
}

// Send accepts cmd for clientID. The order of the steps is the design:
//
//  1. Validate what needs neither the clock nor the database.
//  2. Idempotency fast path: a retry gets the stored body. This comes before
//     any time-dependent rule, so a retried OTP whose expires_at has passed
//     still gets its original 202 rather than a 400.
//  3. Time rules, template, required variables (across the requested
//     channels, independent of preferences, so the same request is valid or
//     invalid whatever the user's settings: A8), phone normalisation.
//  4. One transaction: notification (the authoritative idempotency check),
//     recipient, decisions, deliveries, stored response.
//  5. After commit, enqueue. Never inside the transaction: a worker could read
//     an ID before the commit is visible, find no row and ack it.
//
// Errors are domain errors: *domain.ValidationError,
// *domain.InvalidRecipientError, *domain.TemplateDataError,
// domain.ErrTemplateNotFound, domain.ErrIdempotencyKeyReused,
// domain.ErrUnavailable.
func (s *Service) Send(ctx context.Context, clientID uuid.UUID, cmd SendCommand) (Result, error) {
	if err := cmd.Validate(); err != nil {
		return Result{}, err
	}
	hash := cmd.Hash()

	rec, found, err := s.store.FindByIdempotencyKey(ctx, clientID, cmd.IdempotencyKey)
	if err != nil {
		return Result{}, fmt.Errorf("send: %w", err)
	}
	if found {
		return s.replay(rec, hash, cmd.Priority)
	}

	now := s.clock.Now()
	if err := s.checkTimes(cmd, now); err != nil {
		return Result{}, err
	}
	meta, err := s.catalog.Meta(ctx, cmd.TemplateKey)
	if err != nil {
		return Result{}, fmt.Errorf("send: %w", err)
	}
	channels := cmd.Channels
	if channels == nil {
		channels = meta.DefaultChannels
	}
	if missing := missingVars(meta, channels, cmd.Data); len(missing) > 0 {
		return Result{}, domain.NewTemplateDataError(missing)
	}
	e164, phoneInvalid := s.normalisePhone(cmd.To.Phone)

	n := &domain.Notification{
		ID:              s.ids.New(),
		ClientID:        clientID,
		Type:            domain.NotificationTransactional,
		IdempotencyKey:  cmd.IdempotencyKey,
		RequestHash:     hash,
		TemplateKey:     meta.Key,
		TemplateVersion: meta.ActiveVersion, // pinned: a later publish doesn't change this send
		Category:        meta.Category.Name,
		Priority:        cmd.Priority,
		Channels:        cmd.Channels, // as requested; nil means the defaults
		Data:            cmd.Data,
		Status:          domain.NotificationDispatched,
		SendAt:          cmd.SendAt,
		ExpiresAt:       cmd.ExpiresAt,
	}

	var (
		p        planned
		body     []byte
		existing *domain.IdempotencyRecord
	)
	err = s.runTx(ctx, func(tx Tx) error {
		inserted, rec, err := tx.InsertNotification(ctx, n)
		if err != nil {
			return err
		}
		if !inserted {
			// A concurrent request with the same key committed first (the
			// fast path missed it by milliseconds). See InsertNotification for
			// why no locking is needed. Nothing was written; commit is a no-op.
			existing = &rec
			return nil
		}
		// An invalid phone is not stored: the user's existing phone, if any,
		// is kept (the upsert ignores empty fields), and SMS is skipped below.
		if _, err := tx.UpsertUser(ctx, domain.User{
			ID: cmd.To.UserID, Name: cmd.To.Name, Email: cmd.To.Email, PhoneE164: e164, Locale: cmd.To.Locale,
		}); err != nil {
			return err
		}
		state, err := tx.RecipientState(ctx, cmd.To.UserID, meta.Category.Name)
		if err != nil {
			return err
		}
		state.PhoneInvalid = phoneInvalid

		decisions := prefs.Resolve(prefs.Input{
			Channels: channels, Category: meta.Category, HasSource: hasSource(meta), State: state,
		})
		p = plan(n, cmd.To.UserID, decisions, now, s.cfg.Horizon, s.cfg.MaxAttempts, s.ids)
		if err := tx.InsertDeliveries(ctx, p.deliveries); err != nil {
			return err
		}
		if body, err = s.cfg.Encode(accepted(n.ID, p.deliveries)); err != nil {
			return fmt.Errorf("encode response: %w", err)
		}
		return tx.SaveResponse(ctx, n.ID, body)
	})
	if err != nil {
		return Result{}, fmt.Errorf("send: %w", err)
	}
	if existing != nil {
		return s.replay(*existing, hash, cmd.Priority)
	}

	deferred := s.enqueue(ctx, n, p)
	s.metrics.accepted.WithLabelValues(string(cmd.Priority)).Inc()
	return Result{Body: body, Deferred: deferred}, nil
}

// replay answers a request whose key is already stored: the stored body if it
// is the same request, otherwise ErrIdempotencyKeyReused. The body is written
// in the inserting transaction, so it is only missing once retention cleared
// it: ErrIdempotencyWindowExpired, never a second send.
func (s *Service) replay(rec domain.IdempotencyRecord, hash [32]byte, p domain.Priority) (Result, error) {
	if rec.RequestHash != hash {
		return Result{}, domain.ErrIdempotencyKeyReused
	}
	if len(rec.Response) == 0 {
		return Result{}, domain.ErrIdempotencyWindowExpired
	}
	s.metrics.replays.WithLabelValues(string(p)).Inc()
	return Result{Body: rec.Response, Replayed: true}, nil
}

func (s *Service) checkTimes(cmd SendCommand, now time.Time) error {
	// A send_at in the past is fine: it means now (plan handles it).
	if cmd.SendAt != nil && cmd.SendAt.After(now.Add(s.cfg.MaxSendAt)) {
		return &domain.ValidationError{
			Field: "send_at",
			Msg:   fmt.Sprintf("at most %d days ahead", int(s.cfg.MaxSendAt/(24*time.Hour))),
		}
	}
	if cmd.ExpiresAt != nil && !cmd.ExpiresAt.After(now) {
		return &domain.ValidationError{Field: "expires_at", Msg: "already passed"}
	}
	return nil
}

// missingVars returns the required variables of the requested channels that
// data lacks, each once. A null value counts as missing. Channels the template
// can't render contribute nothing: they are SKIPPED no_template, not an error.
func missingVars(meta domain.TemplateMeta, channels []domain.Channel, data map[string]any) []string {
	seen := map[string]bool{}
	var missing []string
	for _, ch := range channels {
		for _, v := range meta.Channels[ch].RequiredVars {
			if seen[v] {
				continue
			}
			seen[v] = true
			if val, ok := data[v]; !ok || val == nil {
				missing = append(missing, v)
			}
		}
	}
	return missing
}

func hasSource(meta domain.TemplateMeta) map[domain.Channel]bool {
	out := make(map[domain.Channel]bool, len(meta.Channels))
	for ch := range meta.Channels {
		out[ch] = true
	}
	return out
}

// normalisePhone returns the E.164 form of raw. invalid is true if raw was
// given but can't be used; "" is neither.
func (s *Service) normalisePhone(raw string) (e164 string, invalid bool) {
	if raw == "" {
		return "", false
	}
	e164, err := phone.Normalize(raw, s.cfg.PhoneRegion)
	if err != nil {
		return "", true
	}
	return e164, false
}

func accepted(id uuid.UUID, ds []domain.Delivery) Accepted {
	a := Accepted{ID: id, Deliveries: make([]AcceptedDelivery, len(ds))}
	for i, d := range ds {
		a.Deliveries[i] = AcceptedDelivery{Channel: d.Channel, ID: d.ID, Status: d.Status, Reason: d.SkipReason}
	}
	return a
}

// enqueue writes the committed deliveries to Redis and reports whether any
// write failed (deferred). A failure is not an error: the rows are committed
// with enqueued_at NULL, and the sweeper's rule R1 enqueues them.
func (s *Service) enqueue(ctx context.Context, n *domain.Notification, p planned) (deferred bool) {
	if len(p.now) == 0 && len(p.later) == 0 {
		return false
	}
	// The notification is accepted whether or not the client is still there,
	// so finishing the enqueue doesn't depend on its context. Bounded, so a
	// hung Redis can't hold the request open.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), enqueueTimeout)
	defer cancel()

	var (
		done []uuid.UUID
		errs []error
	)
	if len(p.now) > 0 {
		if err := s.queue.Enqueue(ctx, p.now); err != nil {
			errs = append(errs, err)
		} else {
			done = append(done, p.nowIDs()...)
		}
	}
	if len(p.later) > 0 {
		if err := s.queue.Delay(ctx, p.later); err != nil {
			errs = append(errs, err)
		} else {
			done = append(done, p.laterIDs()...)
		}
	}

	// Best effort. If this fails after a successful write, R1 re-adds the
	// entries: a duplicate, which the idempotent claim makes harmless. That is
	// the right side to fail on; the other side would be a lost message.
	if len(done) > 0 {
		if err := s.store.MarkEnqueued(ctx, done); err != nil {
			s.log.Warn("mark enqueued failed; the sweeper will re-add the entries",
				slog.String("notification_id", n.ID.String()), logging.Err(err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		s.metrics.deferred.WithLabelValues(string(n.Priority)).Inc()
		s.log.Warn("enqueue deferred; the sweeper will enqueue",
			slog.String("notification_id", n.ID.String()), logging.Err(err))
		return true
	}
	return false
}
