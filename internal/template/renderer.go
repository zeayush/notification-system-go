package template

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sync/singleflight"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Renderer renders pinned template versions. It is safe for concurrent use.
//
// Versions are immutable, so a compiled source never goes stale and is cached
// for the life of the process, as is the fact that a source doesn't exist (the
// renderer is only asked about versions that exist, and a version's sources are
// all inserted in the transaction that creates it). The cache grows with the
// (version, channel, locale) triples actually rendered: a few hundred entries.
type Renderer struct {
	store SourceStore
	cache sync.Map // domain.TemplateRef → *compiled; a nil *compiled means no such source
	group singleflight.Group
}

// NewRenderer returns a Renderer that loads sources from store.
func NewRenderer(store SourceStore) *Renderer {
	if store == nil {
		panic("template.NewRenderer: nil store")
	}
	return &Renderer{store: store}
}

// Render renders ref for v. It tries ref.Locale, then its language ("hi" for
// "hi-IN"), then English, and reports the locale it used in Rendered.Locale.
//
// Errors: ErrNoTemplate (skip the delivery); *domain.TemplateDataError and
// *RenderError (permanent: the same input fails the same way); anything else
// comes from the store and is worth retrying.
func (r *Renderer) Render(ctx context.Context, ref domain.TemplateRef, v Vars) (Rendered, error) {
	for _, locale := range localeChain(ref.Locale) {
		try := ref
		try.Locale = locale
		c, err := r.load(ctx, try)
		if err != nil {
			return Rendered{}, err
		}
		if c != nil {
			return c.execute(v)
		}
	}
	return Rendered{}, fmt.Errorf("%w: %s", ErrNoTemplate, ref)
}

// localeChain lists the locales to try for locale, most specific first.
func localeChain(locale string) []string {
	chain := make([]string, 0, 3)
	add := func(l string) {
		if l != "" && !slices.Contains(chain, l) {
			chain = append(chain, l)
		}
	}
	add(locale)
	if lang, _, ok := strings.Cut(locale, "-"); ok {
		add(lang)
	}
	add(domain.DefaultLocale)
	return chain
}

// load returns ref's compiled source, or nil if there is no such source.
func (r *Renderer) load(ctx context.Context, ref domain.TemplateRef) (*compiled, error) {
	if c, ok := r.cache.Load(ref); ok {
		return c.(*compiled), nil
	}
	return shared(ctx, &r.group, ref.String(), func(ctx context.Context) (*compiled, error) {
		src, err := r.store.Source(ctx, ref)
		if errors.Is(err, domain.ErrNotFound) {
			r.cache.Store(ref, (*compiled)(nil))
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("load template %s: %w", ref, err)
		}
		c, err := compile(src, Funcs())
		if err != nil {
			// It compiled when it was stored, so this is a bug or a hand-edited
			// row. Permanent either way: retrying compiles the same text.
			return nil, &RenderError{Ref: ref, Field: "source", Err: err}
		}
		r.cache.Store(ref, c)
		return c, nil
	})
}
