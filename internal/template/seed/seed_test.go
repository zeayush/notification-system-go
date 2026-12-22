package seed_test

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	_ "time/tzdata" // the templates print instants in Asia/Kolkata

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/template"
	"github.com/zeayush/notification-system-go/internal/template/seed"
)

// The hotel repo's Kind constants (its docs/PLAN.md §8). The keys must match
// them exactly: the hotel sends the kind as the template key.
var hotelKinds = []string{
	"booking_held", "hold_expiring", "hold_expired", "booking_confirmed", "checkin_reminder",
	"booking_cancelled", "refund_processed", "waitlist_joined", "waitlist_offer", "late_payment_refunded",
}

func loadHotel(t *testing.T) []seed.File {
	t.Helper()
	files, err := seed.Load(seed.HotelFS())
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestHotelKeysMatchKinds(t *testing.T) {
	t.Parallel()
	var keys []string
	for _, f := range loadHotel(t) {
		keys = append(keys, f.Key)
	}
	if !slices.Equal(keys, slices.Sorted(slices.Values(hotelKinds))) {
		t.Errorf("keys = %v, want %v", keys, hotelKinds)
	}
}

// Every source validates with no errors and no warnings: a seed template that
// needs a fourth SMS segment or forgets a variable fails CI (A21).
func TestHotelSourcesValidateClean(t *testing.T) {
	t.Parallel()
	for _, f := range loadHotel(t) {
		channels := map[domain.Channel]bool{}
		for _, src := range f.Sources {
			ws, err := template.Validate(src)
			if err != nil {
				t.Errorf("%s %s/%s: %v", f.Key, src.Channel, src.Locale, err)
			}
			for _, w := range ws {
				t.Errorf("%s %s/%s: warning %s: %s", f.Key, src.Channel, src.Locale, w.Code, w.Msg)
			}
			channels[src.Channel] = true
		}
		if len(channels) != len(domain.DeliverableChannels()) {
			t.Errorf("%s has channels %v, want push, email and sms", f.Key, slices.Collect(maps.Keys(channels)))
		}
	}
}

func TestApplyInstallsOnceAndRenders(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	files := loadHotel(t)
	store := newMemStore()
	admin := template.NewAdmin(store, template.NewRenderer(store))

	published, err := seed.Apply(ctx, admin, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(published) != len(files) {
		t.Errorf("published %v, want all %d", published, len(files))
	}
	again, err := seed.Apply(ctx, admin, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Errorf("second run published %v, want nothing", again)
	}

	for _, f := range files {
		// With the full example, and with only the data some channel requires
		// (every optional variable absent, A20).
		required := map[string]any{}
		for _, src := range f.Sources {
			for _, name := range src.RequiredVars {
				required[name] = f.Example[name]
			}
		}
		for name, data := range map[string]map[string]any{"example": f.Example, "required only": required} {
			previewClean(t, admin, f.Key, name, data)
		}
	}
}

// PLAN Day 2 done-when, with the exact payload of the curl check.
func TestBookingConfirmedDoneWhen(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	admin := template.NewAdmin(store, template.NewRenderer(store))
	if _, err := seed.Apply(t.Context(), admin, loadHotel(t)); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(`{"reservation_id":"R1","check_in":"2027-01-24","amount_paise":845000}`)))
	dec.UseNumber()
	var data map[string]any
	if err := dec.Decode(&data); err != nil {
		t.Fatal(err)
	}
	ps := previewClean(t, admin, "booking_confirmed", "curl", data)
	if len(ps) != 3 {
		t.Fatalf("rendered %d channels, want 3", len(ps))
	}
	if got := ps[2].Rendered.Body; got != "Booking R1 is confirmed. Check-in 24 Jan 2027. Paid Rs. 8,450.00. See you soon!" {
		t.Errorf("sms = %q", got)
	}
}

func previewClean(t *testing.T, admin *template.Admin, key, name string, data map[string]any) []template.Preview {
	t.Helper()
	ps, err := admin.Preview(t.Context(), key, 0, template.Vars{
		Data: data,
		User: template.UserVars{Name: "Asha", Locale: "en", Timezone: "Asia/Kolkata"},
		Meta: template.MetaVars{DeliveryID: "preview", UnsubscribeURL: "https://notify.example/u/x"},
	})
	if err != nil {
		t.Fatalf("%s (%s): %v", key, name, err)
	}
	for _, p := range ps {
		if p.Err != "" {
			t.Errorf("%s %s (%s): %s", key, p.Channel, name, p.Err)
		}
		for _, w := range p.Warnings {
			t.Errorf("%s %s (%s): warning %s: %s", key, p.Channel, name, w.Code, w.Msg)
		}
	}
	return ps
}

func TestLoadRejectsBadFiles(t *testing.T) {
	t.Parallel()
	tests := map[string]fstest.MapFS{
		"no files":      {},
		"key mismatch":  {"a.json": {Data: []byte(`{"key":"b"}`)}},
		"unknown field": {"a.json": {Data: []byte(`{"key":"a","sauces":[]}`)}},
		"missing html":  {"a.json": {Data: []byte(`{"key":"a","sources":[{"channel":"email","body_html_file":"a.email.html"}]}`)}},
		"not json":      {"a.json": {Data: []byte(`{`)}},
	}
	for name, fsys := range tests {
		if _, err := seed.Load(fsys); err == nil {
			t.Errorf("%s: Load succeeded", name)
		}
	}
}

// memStore is an in-memory template.AdminStore and template.SourceStore.
type memStore struct {
	mu        sync.Mutex
	templates map[string]*memTemplate
}

type memTemplate struct {
	info     domain.TemplateInfo
	versions map[int][]domain.TemplateSource
}

func newMemStore() *memStore { return &memStore{templates: map[string]*memTemplate{}} }

func (m *memStore) CreateTemplate(_ context.Context, key, category string, defaults []domain.Channel) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.templates[key]; ok {
		return domain.ErrConflict
	}
	m.templates[key] = &memTemplate{
		info:     domain.TemplateInfo{Key: key, Category: category, DefaultChannels: defaults},
		versions: map[int][]domain.TemplateSource{},
	}
	return nil
}

func (m *memStore) CreateVersion(_ context.Context, key string, srcs []domain.TemplateSource) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.templates[key]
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

func (m *memStore) Publish(_ context.Context, key string, version int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.templates[key]
	if !ok || t.versions[version] == nil {
		return domain.ErrNotFound
	}
	t.info.ActiveVersion = version
	return nil
}

func (m *memStore) Template(_ context.Context, key string) (domain.TemplateInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.templates[key]
	if !ok {
		return domain.TemplateInfo{}, domain.ErrTemplateNotFound
	}
	info := t.info
	info.Versions = slices.Sorted(maps.Keys(t.versions))
	return info, nil
}

func (m *memStore) VersionSources(_ context.Context, key string, version int) ([]domain.TemplateSource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.templates[key]; ok && t.versions[version] != nil {
		return slices.Clone(t.versions[version]), nil
	}
	return nil, domain.ErrNotFound
}

func (m *memStore) Source(_ context.Context, ref domain.TemplateRef) (domain.TemplateSource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.templates[ref.Template]; ok {
		for _, s := range t.versions[ref.Version] {
			if s.Channel == ref.Channel && s.Locale == ref.Locale {
				return s, nil
			}
		}
	}
	return domain.TemplateSource{}, domain.ErrNotFound
}
