package receipts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
)

// ProviderTracking names opens, clicks and unsubscribes: they come from our
// own tracking endpoints, not from a provider.
const ProviderTracking = "tracking"

// maxUserAgent bounds the stored User-Agent; real ones are well under it.
const maxUserAgent = 256

// Meta is what an HTTP request tells us about who opened or clicked. The IP
// is truncated before it is stored (/24 for IPv4, /48 for IPv6): enough to
// tell a mail scanner's network from a reader's, not enough to identify a
// person.
type Meta struct {
	UserAgent string
	IP        string
}

// Metrics are the receipt metrics.
type Metrics struct {
	receipts *prometheus.CounterVec
}

// NewMetrics registers the receipt metrics with reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		receipts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notif_receipts_total",
			Help: "Receipts applied, by event type and result (moved, not_ahead, parked, not_found, refused).",
		}, []string{"event", "result"}),
	}
	reg.MustRegister(m.receipts)
	return m
}

func (m *Metrics) observe(ev domain.EventType, result string) {
	m.receipts.WithLabelValues(string(ev), result).Inc()
}

// Service applies receipts.
type Service struct {
	st    Store
	clock clock.Clock
	log   *slog.Logger
	m     *Metrics
}

// New returns a Service.
func New(st Store, c clock.Clock, log *slog.Logger, m *Metrics) *Service {
	if st == nil || c == nil || log == nil || m == nil {
		panic("receipts.New: nil dependency")
	}
	return &Service{st: st, clock: c, log: log, m: m}
}

// Opened records that delivery id's email was opened (its pixel was loaded).
// An unknown ID is not an error: tracking endpoints must not reveal which
// IDs exist.
func (s *Service) Opened(ctx context.Context, id uuid.UUID, meta Meta) error {
	return s.advance(ctx, id, domain.StatusOpened, s.event(domain.EventOpened, meta))
}

// Clicked records a click on a tracked link to target. Only target's host is
// stored: query strings can carry personal data (reset tokens, addresses).
func (s *Service) Clicked(ctx context.Context, id uuid.UUID, target string, meta Meta) error {
	ev := s.event(domain.EventClicked, meta)
	if u, err := url.Parse(target); err == nil && u.Hostname() != "" {
		ev.Meta["host"] = strings.ToLower(u.Hostname())
	}
	return s.advance(ctx, id, domain.StatusClicked, ev)
}

// Unsubscribed turns off the delivery's category on its channel for its
// user. It is idempotent. A mandatory category returns a
// *domain.ValidationError; an unknown ID returns nil.
func (s *Service) Unsubscribed(ctx context.Context, id uuid.UUID, meta Meta) error {
	ev := s.event(domain.EventUnsubscribed, meta)
	err := s.st.Unsubscribe(ctx, id, ev)
	var verr *domain.ValidationError
	switch {
	case err == nil:
		s.m.observe(ev.Type, "moved")
		return nil
	case errors.Is(err, domain.ErrNotFound):
		s.m.observe(ev.Type, "not_found")
		s.log.DebugContext(ctx, "unsubscribe for an unknown delivery", "delivery_id", id)
		return nil
	case errors.As(err, &verr):
		s.m.observe(ev.Type, "refused")
		return err
	default:
		return fmt.Errorf("unsubscribe %s: %w", id, err)
	}
}

func (s *Service) advance(ctx context.Context, id uuid.UUID, to domain.Status, ev domain.Event) error {
	res, err := s.st.AdvanceByID(ctx, id, to, ev)
	if err != nil {
		return fmt.Errorf("%s %s: %w", ev.Type, id, err)
	}
	switch res {
	case domain.Moved:
		s.m.observe(ev.Type, "moved")
	case domain.NotAhead:
		s.m.observe(ev.Type, "not_ahead")
	case domain.NotFound:
		s.m.observe(ev.Type, "not_found")
		s.log.DebugContext(ctx, "receipt for an unknown delivery", "delivery_id", id, "event", ev.Type)
	case domain.NotYetSent:
		// A22: the worker still owns the row; its outcome would overwrite
		// ours. The reconciler applies this once the row is SENT. The event
		// itself is already recorded.
		provider := ev.Provider
		if provider == "" {
			provider = ProviderTracking
		}
		if err := s.st.Park(ctx, domain.PendingReceipt{
			Provider:      provider,
			DeliveryID:    id,
			To:            to,
			Event:         ev,
			EventRecorded: true,
			ReceivedAt:    ev.At,
		}); err != nil {
			return fmt.Errorf("park %s %s: %w", ev.Type, id, err)
		}
		s.m.observe(ev.Type, "parked")
	}
	return nil
}

func (s *Service) event(t domain.EventType, meta Meta) domain.Event {
	m := map[string]any{}
	if ua := boundUTF8(meta.UserAgent, maxUserAgent); ua != "" {
		m["ua"] = ua
	}
	if n := TruncateIP(meta.IP); n != "" {
		m["net"] = n
	}
	return domain.Event{Type: t, Meta: m, At: s.clock.Now()}
}

// TruncateIP returns the network of ip: a.b.c.0/24 for IPv4 (and IPv4-mapped
// IPv6), a /48 for IPv6, or "" if ip doesn't parse. A zone is dropped.
func TruncateIP(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	a = a.Unmap().WithZone("")
	bits := 48
	if a.Is4() {
		bits = 24
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return ""
	}
	return p.String()
}

// boundUTF8 cuts s to at most n bytes without splitting a rune, and replaces
// invalid UTF-8 (Postgres rejects it in JSONB).
func boundUTF8(s string, n int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
