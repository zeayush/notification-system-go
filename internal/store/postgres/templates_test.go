package postgres_test

import (
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
)

func sources() []domain.TemplateSource {
	return []domain.TemplateSource{
		{
			TemplateRef:  domain.TemplateRef{Channel: domain.ChannelEmail, Locale: "en"},
			Subject:      "Booking {{.reservation_id}} confirmed",
			BodyText:     "Paid {{money .amount_paise}}",
			BodyHTML:     "<p>Paid {{money .amount_paise}}</p>",
			Link:         "https://hotel.example/r/{{.reservation_id}}",
			RequiredVars: []string{"amount_paise", "reservation_id"},
			OptionalVars: []string{"hotel_name"},
		},
		{
			TemplateRef:    domain.TemplateRef{Channel: domain.ChannelSMS, Locale: "en"},
			BodyText:       "Booking {{.reservation_id}} confirmed",
			ProviderParams: map[string]map[string]string{"msg91": {"template_id": "1107"}},
			RequiredVars:   []string{"reservation_id"},
		},
		{
			TemplateRef:  domain.TemplateRef{Channel: domain.ChannelSMS, Locale: "hi"},
			BodyText:     "बुकिंग {{.reservation_id}} पक्की",
			RequiredVars: []string{"reservation_id"},
		},
	}
}

func TestCreateTemplate(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	ctx := t.Context()
	defaults := []domain.Channel{domain.ChannelEmail, domain.ChannelSMS}

	if err := st.CreateTemplate(ctx, "booking_confirmed", "transactional", defaults); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTemplate(ctx, "booking_confirmed", "transactional", defaults); !errors.Is(err, domain.ErrConflict) {
		t.Errorf("duplicate = %v, want ErrConflict", err)
	}
	var ve *domain.ValidationError
	if err := st.CreateTemplate(ctx, "other", "promos", defaults); !errors.As(err, &ve) || ve.Field != "category" {
		t.Errorf("unknown category = %v, want a category ValidationError", err)
	}

	info, err := st.Template(ctx, "booking_confirmed")
	if err != nil {
		t.Fatal(err)
	}
	if info.Category != "transactional" || !slices.Equal(info.DefaultChannels, defaults) ||
		info.ActiveVersion != 0 || len(info.Versions) != 0 || info.CreatedAt.IsZero() {
		t.Errorf("info = %+v", info)
	}
	if _, err := st.Template(ctx, "nope"); !errors.Is(err, domain.ErrTemplateNotFound) {
		t.Errorf("unknown template = %v, want ErrTemplateNotFound", err)
	}
}

func TestCreateVersionRoundTrips(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	ctx := t.Context()
	if err := st.CreateTemplate(ctx, "booking_confirmed", "transactional", []domain.Channel{domain.ChannelEmail}); err != nil {
		t.Fatal(err)
	}

	for want := 1; want <= 2; want++ {
		v, err := st.CreateVersion(ctx, "booking_confirmed", sources())
		if err != nil {
			t.Fatal(err)
		}
		if v != want {
			t.Errorf("version = %d, want %d", v, want)
		}
	}

	got, err := st.VersionSources(ctx, "booking_confirmed", 2)
	if err != nil {
		t.Fatal(err)
	}
	want := sources()
	// Ordered by channel, locale; empty fields round-trip as "", nil lists as empty.
	if len(got) != len(want) {
		t.Fatalf("got %d sources, want %d", len(got), len(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Template != "booking_confirmed" || g.Version != 2 || g.Channel != w.Channel || g.Locale != w.Locale ||
			g.Subject != w.Subject || g.BodyText != w.BodyText || g.BodyHTML != w.BodyHTML || g.PushTitle != "" ||
			g.Link != w.Link || !slices.Equal(g.RequiredVars, w.RequiredVars) || len(g.OptionalVars) != len(w.OptionalVars) {
			t.Errorf("source %d = %+v, want %+v", i, g, w)
		}
	}
	if got[1].ProviderParams["msg91"]["template_id"] != "1107" {
		t.Errorf("provider params = %v", got[1].ProviderParams)
	}

	src, err := st.Source(ctx, domain.TemplateRef{Template: "booking_confirmed", Version: 1, Channel: domain.ChannelSMS, Locale: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if src.BodyText != want[2].BodyText {
		t.Errorf("Source body = %q", src.BodyText)
	}
	if _, err := st.Source(ctx, domain.TemplateRef{Template: "booking_confirmed", Version: 1, Channel: domain.ChannelPush, Locale: "en"}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing source = %v, want ErrNotFound", err)
	}
	if _, err := st.VersionSources(ctx, "booking_confirmed", 3); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing version = %v, want ErrNotFound", err)
	}
	if _, err := st.CreateVersion(ctx, "nope", sources()); !errors.Is(err, domain.ErrTemplateNotFound) {
		t.Errorf("version of unknown template = %v, want ErrTemplateNotFound", err)
	}
}

// The row lock makes concurrent creators take turns: no duplicate numbers, no
// primary-key violation.
func TestCreateVersionConcurrent(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	ctx := t.Context()
	if err := st.CreateTemplate(ctx, "k", "transactional", []domain.Channel{domain.ChannelSMS}); err != nil {
		t.Fatal(err)
	}
	const n = 8
	versions := make([]int, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { versions[i], errs[i] = st.CreateVersion(ctx, "k", sources()[1:2]) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(versions)
	for i, v := range versions {
		if v != i+1 {
			t.Fatalf("versions = %v, want 1..%d", versions, n)
		}
	}
}

func TestPublishAndActiveMeta(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	ctx := t.Context()
	if err := st.CreateTemplate(ctx, "booking_confirmed", "transactional", []domain.Channel{domain.ChannelEmail, domain.ChannelSMS}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ActiveMeta(ctx, "booking_confirmed"); !errors.Is(err, domain.ErrTemplateNotFound) {
		t.Errorf("unpublished = %v, want ErrTemplateNotFound", err)
	}
	if err := st.Publish(ctx, "booking_confirmed", 1); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("publishing a missing version = %v, want ErrNotFound", err)
	}
	if _, err := st.CreateVersion(ctx, "booking_confirmed", sources()); err != nil {
		t.Fatal(err)
	}
	if err := st.Publish(ctx, "booking_confirmed", 1); err != nil {
		t.Fatal(err)
	}

	m, err := st.ActiveMeta(ctx, "booking_confirmed")
	if err != nil {
		t.Fatal(err)
	}
	if m.ActiveVersion != 1 || m.Category != (domain.Category{Name: "transactional"}) ||
		!slices.Equal(m.DefaultChannels, []domain.Channel{domain.ChannelEmail, domain.ChannelSMS}) {
		t.Errorf("meta = %+v", m)
	}
	if sms := m.Channels[domain.ChannelSMS]; !slices.Equal(sms.Locales, []string{"en", "hi"}) ||
		!slices.Equal(sms.RequiredVars, []string{"reservation_id"}) {
		t.Errorf("sms meta = %+v", sms)
	}
	if _, ok := m.Channels[domain.ChannelPush]; ok || len(m.Channels) != 2 {
		t.Errorf("channels = %v, want email and sms only", m.Channels)
	}
	if _, err := st.ActiveMeta(ctx, "nope"); !errors.Is(err, domain.ErrTemplateNotFound) {
		t.Errorf("unknown = %v, want ErrTemplateNotFound", err)
	}

	// A pinned version stays readable after a newer one is published.
	if _, err := st.CreateVersion(ctx, "booking_confirmed", sources()[:1]); err != nil {
		t.Fatal(err)
	}
	if err := st.Publish(ctx, "booking_confirmed", 2); err != nil {
		t.Fatal(err)
	}
	v1, err := st.VersionMeta(ctx, "booking_confirmed", 1)
	if err != nil {
		t.Fatal(err)
	}
	if v1.ActiveVersion != 1 || len(v1.Channels) != 2 {
		t.Errorf("v1 meta = %+v, want version 1 with both channels", v1)
	}
	if _, err := st.VersionMeta(ctx, "booking_confirmed", 9); !errors.Is(err, domain.ErrTemplateNotFound) {
		t.Errorf("unknown version = %v, want ErrTemplateNotFound", err)
	}

	info, err := st.Template(ctx, "booking_confirmed")
	if err != nil {
		t.Fatal(err)
	}
	if info.ActiveVersion != 2 || !slices.Equal(info.Versions, []int{1, 2}) {
		t.Errorf("info = %+v", info)
	}
}

func TestActiveMetaMandatoryCategory(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	ctx := t.Context()
	if err := st.CreateTemplate(ctx, "otp", "security", []domain.Channel{domain.ChannelSMS}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateVersion(ctx, "otp", sources()[1:2]); err != nil {
		t.Fatal(err)
	}
	if err := st.Publish(ctx, "otp", 1); err != nil {
		t.Fatal(err)
	}
	m, err := st.ActiveMeta(ctx, "otp")
	if err != nil {
		t.Fatal(err)
	}
	if !m.Category.Mandatory {
		t.Errorf("category = %+v, want mandatory", m.Category)
	}
}
