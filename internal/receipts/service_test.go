package receipts

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
)

type fakeStore struct {
	advance   domain.Advance
	err       error
	unsubErr  error
	events    []domain.Event
	tos       []domain.Status
	parked    []domain.PendingReceipt
	unsubbed  []uuid.UUID
	parkError error
}

func (f *fakeStore) AdvanceByID(_ context.Context, _ uuid.UUID, to domain.Status, ev domain.Event) (domain.Advance, error) {
	f.events = append(f.events, ev)
	f.tos = append(f.tos, to)
	return f.advance, f.err
}

func (f *fakeStore) AdvanceByProviderMsg(context.Context, string, string, domain.Status, domain.Event) (domain.Advance, error) {
	return 0, errors.New("not used")
}

func (f *fakeStore) Park(_ context.Context, r domain.PendingReceipt) error {
	f.parked = append(f.parked, r)
	return f.parkError
}

func (f *fakeStore) Unsubscribe(_ context.Context, id uuid.UUID, ev domain.Event) error {
	f.unsubbed = append(f.unsubbed, id)
	f.events = append(f.events, ev)
	return f.unsubErr
}

var t0 = time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

func newService(st *fakeStore) *Service {
	return New(st, clock.NewManual(t0), slog.New(slog.NewTextHandler(io.Discard, nil)), NewMetrics(prometheus.NewRegistry()))
}

func TestOpened_BuildsTheEvent(t *testing.T) {
	t.Parallel()
	st := &fakeStore{advance: domain.Moved}
	if err := newService(st).Opened(t.Context(), uuid.New(), Meta{UserAgent: "Mail/1.0", IP: "203.0.113.77"}); err != nil {
		t.Fatal(err)
	}
	ev := st.events[0]
	if st.tos[0] != domain.StatusOpened || ev.Type != domain.EventOpened || !ev.At.Equal(t0) {
		t.Errorf("→ %s %+v", st.tos[0], ev)
	}
	if ev.Meta["ua"] != "Mail/1.0" || ev.Meta["net"] != "203.0.113.0/24" {
		t.Errorf("meta = %v", ev.Meta)
	}
	if len(st.parked) != 0 {
		t.Error("a moved receipt was parked")
	}
}

func TestClicked_StoresOnlyTheHost(t *testing.T) {
	t.Parallel()
	st := &fakeStore{advance: domain.Moved}
	target := "https://Example.COM:8443/reset?token=secret&email=a@b.c#frag"
	if err := newService(st).Clicked(t.Context(), uuid.New(), target, Meta{}); err != nil {
		t.Fatal(err)
	}
	ev := st.events[0]
	if st.tos[0] != domain.StatusClicked || ev.Type != domain.EventClicked || ev.Meta["host"] != "example.com" {
		t.Errorf("→ %s %+v", st.tos[0], ev)
	}
	for k, v := range ev.Meta {
		if s, ok := v.(string); ok && (strings.Contains(s, "secret") || strings.Contains(s, "a@b.c")) {
			t.Errorf("meta[%s] = %q leaks the query", k, s)
		}
	}
	if _, ok := ev.Meta["net"]; ok {
		t.Error("an empty IP produced a net")
	}
}

func TestNotYetSentIsParked(t *testing.T) {
	t.Parallel()
	st := &fakeStore{advance: domain.NotYetSent}
	id := uuid.New()
	if err := newService(st).Opened(t.Context(), id, Meta{}); err != nil {
		t.Fatal(err)
	}
	if len(st.parked) != 1 {
		t.Fatalf("parked %d", len(st.parked))
	}
	p := st.parked[0]
	if p.DeliveryID != id || p.To != domain.StatusOpened || p.Provider != ProviderTracking ||
		p.Event.Type != domain.EventOpened || !p.ReceivedAt.Equal(t0) {
		t.Errorf("parked %+v", p)
	}

	st.parkError = errors.New("db down")
	if err := newService(st).Opened(t.Context(), id, Meta{}); err == nil {
		t.Error("a failed park was swallowed")
	}
}

func TestNotFoundAndNotAheadAreNotErrors(t *testing.T) {
	t.Parallel()
	for _, a := range []domain.Advance{domain.NotFound, domain.NotAhead} {
		st := &fakeStore{advance: a}
		if err := newService(st).Clicked(t.Context(), uuid.New(), "https://x.test", Meta{}); err != nil {
			t.Errorf("%v: %v", a, err)
		}
		if len(st.parked) != 0 {
			t.Errorf("%v was parked", a)
		}
	}
}

func TestStoreErrorIsReturned(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	st := &fakeStore{err: boom}
	if err := newService(st).Opened(t.Context(), uuid.New(), Meta{}); !errors.Is(err, boom) {
		t.Errorf("%v; want boom", err)
	}
}

func TestUnsubscribed(t *testing.T) {
	t.Parallel()
	verr := &domain.ValidationError{Field: "category", Msg: "mandatory"}
	boom := errors.New("boom")
	cases := []struct {
		name    string
		storeEr error
		check   func(error) bool
	}{
		{"ok", nil, func(err error) bool { return err == nil }},
		{"unknown delivery", domain.ErrNotFound, func(err error) bool { return err == nil }},
		{"mandatory", verr, func(err error) bool { var v *domain.ValidationError; return errors.As(err, &v) }},
		{"db", boom, func(err error) bool { return errors.Is(err, boom) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			st := &fakeStore{unsubErr: c.storeEr}
			id := uuid.New()
			err := newService(st).Unsubscribed(t.Context(), id, Meta{IP: "2001:db8:abcd:1234::1"})
			if !c.check(err) {
				t.Errorf("err = %v", err)
			}
			if len(st.unsubbed) != 1 || st.unsubbed[0] != id {
				t.Fatalf("unsubscribed %v", st.unsubbed)
			}
			if ev := st.events[0]; ev.Type != domain.EventUnsubscribed || ev.Meta["net"] != "2001:db8:abcd::/48" {
				t.Errorf("event %+v", ev)
			}
		})
	}
}

func TestTruncateIP(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"203.0.113.77":           "203.0.113.0/24",
		"::ffff:203.0.113.77":    "203.0.113.0/24",
		"2001:db8:abcd:1234::1":  "2001:db8:abcd::/48",
		"fe80::1%eth0":           "fe80::/48",
		"":                       "",
		"not-an-ip":              "",
		"203.0.113.77:443":       "", // a host:port is the caller's bug, not an IP
		"[2001:db8::1]":          "",
		"0.0.0.0":                "0.0.0.0/24",
		"255.255.255.255":        "255.255.255.0/24",
		"2001:db8:ffff:ffff::ff": "2001:db8:ffff::/48",
	}
	for in, want := range cases {
		if got := TruncateIP(in); got != want {
			t.Errorf("TruncateIP(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestBoundUTF8(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", maxUserAgent) // 2 bytes each
	got := boundUTF8(long, maxUserAgent)
	if len(got) > maxUserAgent || !utf8.ValidString(got) {
		t.Errorf("len %d valid %v", len(got), utf8.ValidString(got))
	}
	if got := boundUTF8("a\xffb", 10); got != "a\uFFFDb" {
		t.Errorf("invalid UTF-8 → %q", got)
	}
	if got := boundUTF8("short", 10); got != "short" {
		t.Errorf("%q", got)
	}
}
