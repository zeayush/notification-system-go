package template

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// fakeSources is an in-memory SourceStore that counts its calls.
type fakeSources struct {
	srcs map[domain.TemplateRef]domain.TemplateSource

	mu    sync.Mutex
	calls int
	err   error         // returned by the next call only
	gate  chan struct{} // when set, calls block until it is closed
}

func newFakeSources(srcs ...domain.TemplateSource) *fakeSources {
	f := &fakeSources{srcs: make(map[domain.TemplateRef]domain.TemplateSource)}
	for _, s := range srcs {
		f.srcs[s.TemplateRef] = s
	}
	return f
}

func (f *fakeSources) Source(ctx context.Context, ref domain.TemplateRef) (domain.TemplateSource, error) {
	f.mu.Lock()
	f.calls++
	err, gate := f.err, f.gate
	f.err = nil
	f.mu.Unlock()

	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return domain.TemplateSource{}, ctx.Err()
		}
	}
	if err != nil {
		return domain.TemplateSource{}, err
	}
	src, ok := f.srcs[ref]
	if !ok {
		return domain.TemplateSource{}, fmt.Errorf("source %s: %w", ref, domain.ErrNotFound)
	}
	return src, nil
}

func (f *fakeSources) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func smsIn(locale, body string) domain.TemplateSource {
	s := smsSrc()
	s.Locale = locale
	s.BodyText = body
	return s
}

func smsRef(locale string) domain.TemplateRef {
	return domain.TemplateRef{Template: "booking_confirmed", Version: 1, Channel: domain.ChannelSMS, Locale: locale}
}

func TestRenderLocaleFallback(t *testing.T) {
	t.Parallel()
	store := newFakeSources(
		smsIn("en", "Booking {{.reservation_id}} confirmed, {{.amount_paise}}"),
		smsIn("hi", "बुकिंग {{.reservation_id}} पक्की, {{.amount_paise}}"),
	)
	r := NewRenderer(store)
	tests := []struct{ locale, want string }{
		{"hi-IN", "hi"}, // language before English
		{"hi", "hi"},
		{"ta-IN", "en"},
		{"", "en"},
	}
	for _, tc := range tests {
		got, err := r.Render(t.Context(), smsRef(tc.locale), confirmedVars())
		if err != nil {
			t.Fatalf("Render(%q): %v", tc.locale, err)
		}
		if got.Locale != tc.want {
			t.Errorf("Render(%q).Locale = %q, want %q", tc.locale, got.Locale, tc.want)
		}
	}
}

func TestRenderNoTemplate(t *testing.T) {
	t.Parallel()
	r := NewRenderer(newFakeSources(smsSrc()))
	ref := smsRef("en")
	ref.Channel = domain.ChannelPush
	if _, err := r.Render(t.Context(), ref, confirmedVars()); !errors.Is(err, ErrNoTemplate) {
		t.Fatalf("Render = %v, want ErrNoTemplate", err)
	}
}

// Both a compiled source and the absence of one are cached: versions are immutable.
func TestRenderCaches(t *testing.T) {
	t.Parallel()
	store := newFakeSources(smsSrc())
	r := NewRenderer(store)
	for range 3 {
		if _, err := r.Render(t.Context(), smsRef("en"), confirmedVars()); err != nil {
			t.Fatal(err)
		}
	}
	if got := store.Calls(); got != 1 {
		t.Errorf("store calls after 3 renders = %d, want 1", got)
	}

	for range 3 { // "fr" misses, then falls back to the cached "en"
		if _, err := r.Render(t.Context(), smsRef("fr"), confirmedVars()); err != nil {
			t.Fatal(err)
		}
	}
	if got := store.Calls(); got != 2 {
		t.Errorf("store calls after 3 fallback renders = %d, want 2", got)
	}
}

func TestRenderStoreErrorIsNotCached(t *testing.T) {
	t.Parallel()
	store := newFakeSources(smsSrc())
	store.err = fmt.Errorf("query: %w", domain.ErrUnavailable)
	r := NewRenderer(store)

	_, err := r.Render(t.Context(), smsRef("en"), confirmedVars())
	var re *RenderError
	if !errors.Is(err, domain.ErrUnavailable) || errors.As(err, &re) {
		t.Fatalf("Render = %v, want a retryable ErrUnavailable", err)
	}
	if _, err := r.Render(t.Context(), smsRef("en"), confirmedVars()); err != nil {
		t.Fatalf("Render after the store recovered: %v", err)
	}
}

func TestRenderSharesConcurrentLoads(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := newFakeSources(smsSrc())
		store.gate = make(chan struct{})
		r := NewRenderer(store)

		var wg sync.WaitGroup
		errs := make([]error, 10)
		for i := range errs {
			wg.Go(func() {
				_, errs[i] = r.Render(t.Context(), smsRef("en"), confirmedVars())
			})
		}
		synctest.Wait() // every render is waiting on the one load
		if got := store.Calls(); got != 1 {
			t.Errorf("store calls = %d, want 1", got)
		}
		close(store.gate)
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Errorf("Render: %v", err)
			}
		}
	})
}

// A caller that gives up stops waiting, but the load it started carries on for
// the callers still waiting on it.
func TestRenderCallerCancellationDoesNotFailOthers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := newFakeSources(smsSrc())
		store.gate = make(chan struct{})
		r := NewRenderer(store)

		quitter, quit := context.WithCancel(t.Context())
		var quitErr, stayErr error
		var wg sync.WaitGroup
		wg.Go(func() { _, quitErr = r.Render(quitter, smsRef("en"), confirmedVars()) })
		synctest.Wait() // the quitter started the load
		wg.Go(func() { _, stayErr = r.Render(t.Context(), smsRef("en"), confirmedVars()) })
		synctest.Wait()

		quit()
		synctest.Wait()
		close(store.gate)
		wg.Wait()

		if !errors.Is(quitErr, context.Canceled) {
			t.Errorf("quitter: %v, want context.Canceled", quitErr)
		}
		if stayErr != nil {
			t.Errorf("caller that stayed: %v", stayErr)
		}
		if got := store.Calls(); got != 1 {
			t.Errorf("store calls = %d, want 1", got)
		}
	})
}

func TestLocaleChain(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"hi-IN": "hi-IN hi en", "hi": "hi en", "en-GB": "en-GB en", "en": "en", "": "en",
	} {
		if got := fmt.Sprint(localeChain(in)); got != "["+want+"]" {
			t.Errorf("localeChain(%q) = %s, want [%s]", in, got, want)
		}
	}
}
