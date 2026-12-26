package template

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// fakeAdminStore is an in-memory AdminStore and SourceStore with the real
// store's error contract.
type fakeAdminStore struct {
	mu        sync.Mutex
	templates map[string]*fakeTemplate
}

type fakeTemplate struct {
	info     domain.TemplateInfo
	versions map[int][]domain.TemplateSource
}

func newFakeAdminStore() *fakeAdminStore {
	return &fakeAdminStore{templates: make(map[string]*fakeTemplate)}
}

func (f *fakeAdminStore) CreateTemplate(_ context.Context, key, category string, defaults []domain.Channel) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.templates[key]; ok {
		return fmt.Errorf("template %q: %w", key, domain.ErrConflict)
	}
	if !slices.Contains([]string{"security", "transactional", "reminders", "marketing"}, category) {
		return &domain.ValidationError{Field: "category", Msg: "unknown category"}
	}
	f.templates[key] = &fakeTemplate{
		info:     domain.TemplateInfo{Key: key, Category: category, DefaultChannels: defaults},
		versions: make(map[int][]domain.TemplateSource),
	}
	return nil
}

func (f *fakeAdminStore) CreateVersion(_ context.Context, key string, srcs []domain.TemplateSource) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.templates[key]
	if !ok {
		return 0, domain.ErrTemplateNotFound
	}
	v := len(t.versions) + 1
	stored := slices.Clone(srcs)
	for i := range stored {
		stored[i].Version = v
	}
	t.versions[v] = stored
	return v, nil
}

func (f *fakeAdminStore) Publish(_ context.Context, key string, version int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.templates[key]
	if !ok || t.versions[version] == nil {
		return domain.ErrNotFound
	}
	t.info.ActiveVersion = version
	return nil
}

func (f *fakeAdminStore) Template(_ context.Context, key string) (domain.TemplateInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.templates[key]
	if !ok {
		return domain.TemplateInfo{}, domain.ErrTemplateNotFound
	}
	info := t.info
	info.Versions = slices.Sorted(maps.Keys(t.versions))
	return info, nil
}

func (f *fakeAdminStore) VersionSources(_ context.Context, key string, version int) ([]domain.TemplateSource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.templates[key]; ok && t.versions[version] != nil {
		return slices.Clone(t.versions[version]), nil
	}
	return nil, domain.ErrNotFound
}

func (f *fakeAdminStore) Source(_ context.Context, ref domain.TemplateRef) (domain.TemplateSource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.templates[ref.Template]; ok {
		for _, s := range t.versions[ref.Version] {
			if s.Channel == ref.Channel && s.Locale == ref.Locale {
				return s, nil
			}
		}
	}
	return domain.TemplateSource{}, domain.ErrNotFound
}

func newAdmin(t *testing.T) (*Admin, *fakeAdminStore) {
	t.Helper()
	store := newFakeAdminStore()
	a := NewAdmin(store, NewRenderer(store))
	if err := a.CreateTemplate(t.Context(), "booking_confirmed", "transactional",
		[]domain.Channel{domain.ChannelEmail, domain.ChannelSMS}); err != nil {
		t.Fatal(err)
	}
	return a, store
}

func wantValidation(t *testing.T, err error, field, substr string) {
	t.Helper()
	var ve *domain.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want a *domain.ValidationError", err)
	}
	if ve.Field != field || !strings.Contains(ve.Msg, substr) {
		t.Errorf("err = %q (field %q), want field %q containing %q", ve.Msg, ve.Field, field, substr)
	}
}

func TestCreateTemplateValidates(t *testing.T) {
	t.Parallel()
	email := []domain.Channel{domain.ChannelEmail}
	tests := []struct {
		name, key, category string
		defaults            []domain.Channel
		field, substr       string
	}{
		{"bad key", "Booking-Confirmed", "transactional", email, "key", "lower_snake_case"},
		{"no category", "x", "", email, "category", "required"},
		{"no channels", "x", "transactional", nil, "default_channels", "at least one"},
		{"undeliverable", "x", "transactional", []domain.Channel{domain.ChannelWhatsApp}, "default_channels", "not a deliverable"},
		{"duplicate", "x", "transactional", []domain.Channel{domain.ChannelSMS, domain.ChannelSMS}, "default_channels", "twice"},
		{"unknown category (store)", "x", "promos", email, "category", "unknown"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, _ := newAdmin(t)
			wantValidation(t, a.CreateTemplate(t.Context(), tc.key, tc.category, tc.defaults), tc.field, tc.substr)
		})
	}

	a, _ := newAdmin(t)
	err := a.CreateTemplate(t.Context(), "booking_confirmed", "transactional", email)
	if !errors.Is(err, domain.ErrConflict) {
		t.Errorf("creating an existing key = %v, want ErrConflict", err)
	}
}

func TestCreateVersion(t *testing.T) {
	t.Parallel()
	a, store := newAdmin(t)
	sms := smsSrc()
	sms.RequiredVars = []string{"reservation_id", "amount_paise"} // stored sorted
	sms.OptionalVars = []string{"hotel_name"}                     // unused: a warning

	v, ws, err := a.CreateVersion(t.Context(), "booking_confirmed", []domain.TemplateSource{emailSrc(), sms})
	if err != nil {
		t.Fatal(err)
	}
	if v != 1 {
		t.Errorf("version = %d, want 1", v)
	}
	if len(ws) != 1 || ws[0].Code != WarnUnusedVar || ws[0].Channel != domain.ChannelSMS {
		t.Errorf("warnings = %+v, want one unused_var on sms", ws)
	}
	stored, _ := store.VersionSources(t.Context(), "booking_confirmed", 1)
	if got := stored[1].RequiredVars; !slices.Equal(got, []string{"amount_paise", "reservation_id"}) {
		t.Errorf("stored required vars = %v, want sorted", got)
	}
	if stored[0].Template != "booking_confirmed" {
		t.Errorf("stored template = %q", stored[0].Template)
	}

	if v, _, err := a.CreateVersion(t.Context(), "booking_confirmed", []domain.TemplateSource{smsSrc()}); err != nil || v != 2 {
		t.Errorf("second version = %d, %v; want 2", v, err)
	}
	if _, _, err := a.CreateVersion(t.Context(), "nope", []domain.TemplateSource{smsSrc()}); !errors.Is(err, domain.ErrTemplateNotFound) {
		t.Errorf("version of an unknown template = %v, want ErrTemplateNotFound", err)
	}
}

func TestCreateVersionRejects(t *testing.T) {
	t.Parallel()
	hindi := func(body string, vars ...string) domain.TemplateSource {
		s := smsSrc()
		s.Locale = "hi"
		s.BodyText = body
		s.RequiredVars = vars
		return s
	}
	badEmail := emailSrc()
	badEmail.Subject = ""
	tests := []struct {
		name          string
		srcs          []domain.TemplateSource
		field, substr string
	}{
		{"none", nil, "sources", "at least one"},
		{"invalid source names its index", []domain.TemplateSource{smsSrc(), badEmail}, "sources[1].subject", "required"},
		{"duplicate locale", []domain.TemplateSource{smsSrc(), smsSrc()}, "sources[1]", "second sms source for locale en"},
		{
			"locales disagree on vars",
			[]domain.TemplateSource{smsSrc(), hindi("बुकिंग {{.reservation_id}}", "reservation_id")},
			"sources[1].required_vars", "same variables",
		},
		{
			"no English",
			[]domain.TemplateSource{hindi("बुकिंग {{.reservation_id}} {{.amount_paise}}", "amount_paise", "reservation_id")},
			"sources", `no "en" source`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, _ := newAdmin(t)
			_, _, err := a.CreateVersion(t.Context(), "booking_confirmed", tc.srcs)
			wantValidation(t, err, tc.field, tc.substr)
		})
	}
}

func TestPublish(t *testing.T) {
	t.Parallel()
	a, _ := newAdmin(t)
	wantValidation(t, a.Publish(t.Context(), "booking_confirmed", 0), "version", "at least 1")
	if err := a.Publish(t.Context(), "booking_confirmed", 1); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("publishing a missing version = %v, want ErrNotFound", err)
	}
	if _, _, err := a.CreateVersion(t.Context(), "booking_confirmed", []domain.TemplateSource{smsSrc()}); err != nil {
		t.Fatal(err)
	}
	if err := a.Publish(t.Context(), "booking_confirmed", 1); err != nil {
		t.Fatal(err)
	}
	info, err := a.Template(t.Context(), "booking_confirmed")
	if err != nil {
		t.Fatal(err)
	}
	if info.ActiveVersion != 1 || !slices.Equal(info.Versions, []int{1}) {
		t.Errorf("info = %+v, want active 1 of [1]", info)
	}
}

// PLAN Day 2 done-when: preview renders booking_confirmed on every channel.
func TestPreview(t *testing.T) {
	t.Parallel()
	a, _ := newAdmin(t)
	if _, err := a.Preview(t.Context(), "booking_confirmed", 0, confirmedVars()); err == nil {
		t.Error("preview of the active version before any publish succeeded")
	}
	srcs := []domain.TemplateSource{emailSrc(), pushSrc(), smsSrc()}
	if _, _, err := a.CreateVersion(t.Context(), "booking_confirmed", srcs); err != nil {
		t.Fatal(err)
	}
	if err := a.Publish(t.Context(), "booking_confirmed", 1); err != nil {
		t.Fatal(err)
	}

	ps, err := a.Preview(t.Context(), "booking_confirmed", 0, confirmedVars())
	if err != nil {
		t.Fatal(err)
	}
	var channels []domain.Channel
	for _, p := range ps {
		channels = append(channels, p.Channel)
		if p.Err != "" {
			t.Errorf("%s: %s", p.Channel, p.Err)
		}
	}
	if want := []domain.Channel{domain.ChannelPush, domain.ChannelEmail, domain.ChannelSMS}; !slices.Equal(channels, want) {
		t.Errorf("channels = %v, want %v", channels, want)
	}
	if got := ps[1].Rendered.Subject; got != "Booking R-8F3K2Q confirmed" {
		t.Errorf("email subject = %q", got)
	}

	// Data errors are per channel, not a failed preview.
	v := confirmedVars()
	delete(v.Data, "amount_paise")
	ps, err = a.Preview(t.Context(), "booking_confirmed", 1, v)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		needsAmount := p.Channel != domain.ChannelPush
		if got := strings.Contains(p.Err, "amount_paise"); got != needsAmount {
			t.Errorf("%s: Err = %q", p.Channel, p.Err)
		}
	}

	if _, err := a.Preview(t.Context(), "booking_confirmed", 9, v); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("preview of a missing version = %v, want ErrNotFound", err)
	}
}
