package template

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// keyRe is a template key: what the hotel sends as "kind".
var keyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// KeyRule describes a valid template key, for error messages.
const KeyRule = "want lower_snake_case starting with a letter, at most 64 characters"

// ValidKey reports whether key can name a template. The send path checks it
// too, so a malformed kind is a 400, not a template lookup.
func ValidKey(key string) bool { return keyRe.MatchString(key) }

// Admin manages templates: create, add versions, publish, inspect, preview.
type Admin struct {
	store    AdminStore
	renderer *Renderer
}

// NewAdmin returns an Admin. Previews render through renderer, the same path
// as a real delivery, so a preview shows exactly what would be sent.
func NewAdmin(store AdminStore, renderer *Renderer) *Admin {
	if store == nil || renderer == nil {
		panic("template.NewAdmin: nil dependency")
	}
	return &Admin{store: store, renderer: renderer}
}

// CreateTemplate creates key in category with its default channels, the ones a
// send uses when it names none. Errors: *domain.ValidationError,
// domain.ErrConflict if key exists.
func (a *Admin) CreateTemplate(ctx context.Context, key, category string, defaults []domain.Channel) error {
	if !ValidKey(key) {
		return &domain.ValidationError{Field: "key", Msg: KeyRule}
	}
	if category == "" {
		return &domain.ValidationError{Field: "category", Msg: "required"}
	}
	if len(defaults) == 0 {
		return &domain.ValidationError{Field: "default_channels", Msg: "at least one channel"}
	}
	for i, ch := range defaults {
		switch {
		case !ch.Deliverable():
			return &domain.ValidationError{Field: "default_channels", Msg: fmt.Sprintf("%q is not a deliverable channel", truncate(32, string(ch)))}
		case slices.Contains(defaults[:i], ch):
			return &domain.ValidationError{Field: "default_channels", Msg: fmt.Sprintf("%q is listed twice", ch)}
		}
	}
	if err := a.store.CreateTemplate(ctx, key, category, defaults); err != nil {
		return fmt.Errorf("create template %q: %w", key, err)
	}
	return nil
}

// CreateVersion validates srcs and stores them as key's next version, which it
// returns with the sources' warnings. The version is not active until
// published.
//
// Beyond validating each source: a (channel, locale) appears once; every
// channel has an English source, the locale everything falls back to; and the
// locales of a channel require the same variables, because which data a send
// must carry can't depend on the recipient's language.
func (a *Admin) CreateVersion(ctx context.Context, key string, srcs []domain.TemplateSource) (int, []Warning, error) {
	if len(srcs) == 0 {
		return 0, nil, &domain.ValidationError{Field: "sources", Msg: "at least one source"}
	}
	var warnings []Warning
	stored := make([]domain.TemplateSource, len(srcs))
	firstOfChannel := make(map[domain.Channel]int) // channel → index of its first source
	type pair struct {
		ch     domain.Channel
		locale string
	}
	seen := make(map[pair]bool)

	for i, src := range srcs {
		src.Template, src.Version = key, 0
		src.RequiredVars = sortedCopy(src.RequiredVars)
		src.OptionalVars = sortedCopy(src.OptionalVars)

		ws, err := Validate(src)
		if err != nil {
			var ve *domain.ValidationError
			if errors.As(err, &ve) {
				return 0, nil, &domain.ValidationError{Field: fmt.Sprintf("sources[%d].%s", i, ve.Field), Msg: ve.Msg}
			}
			return 0, nil, err
		}
		warnings = append(warnings, ws...)

		p := pair{src.Channel, src.Locale}
		if seen[p] {
			return 0, nil, &domain.ValidationError{Field: fmt.Sprintf("sources[%d]", i), Msg: fmt.Sprintf("a second %s source for locale %s", p.ch, p.locale)}
		}
		seen[p] = true
		if j, ok := firstOfChannel[src.Channel]; !ok {
			firstOfChannel[src.Channel] = i
		} else if !slices.Equal(src.RequiredVars, stored[j].RequiredVars) {
			return 0, nil, &domain.ValidationError{
				Field: fmt.Sprintf("sources[%d].required_vars", i),
				Msg:   fmt.Sprintf("differ from sources[%d]: every locale of a channel must require the same variables", j),
			}
		}
		stored[i] = src
	}
	for _, ch := range domain.DeliverableChannels() { // fixed order: deterministic errors
		if _, ok := firstOfChannel[ch]; ok && !seen[pair{ch, domain.DefaultLocale}] {
			return 0, nil, &domain.ValidationError{Field: "sources", Msg: fmt.Sprintf("%s has no %q source, the fallback locale", ch, domain.DefaultLocale)}
		}
	}

	version, err := a.store.CreateVersion(ctx, key, stored)
	if err != nil {
		return 0, nil, fmt.Errorf("create version of %q: %w", key, err)
	}
	return version, warnings, nil
}

// Publish makes version the active version of key. Sends accepted from then on
// (within CatalogTTL) use it; accepted notifications keep the version they
// pinned. Errors: domain.ErrNotFound for an unknown version.
func (a *Admin) Publish(ctx context.Context, key string, version int) error {
	if version < 1 {
		return &domain.ValidationError{Field: "version", Msg: "must be at least 1"}
	}
	if err := a.store.Publish(ctx, key, version); err != nil {
		return fmt.Errorf("publish %q v%d: %w", key, version, err)
	}
	return nil
}

// Template returns key's admin view, or domain.ErrTemplateNotFound.
func (a *Admin) Template(ctx context.Context, key string) (domain.TemplateInfo, error) {
	info, err := a.store.Template(ctx, key)
	if err != nil {
		return domain.TemplateInfo{}, fmt.Errorf("template %q: %w", key, err)
	}
	return info, nil
}

// Preview renders every channel of key's version for v, in v.User.Locale (with
// the usual fallback). Version 0 means the active version. A channel that fails
// to render reports why in its Err instead of failing the preview; only store
// errors fail it.
func (a *Admin) Preview(ctx context.Context, key string, version int, v Vars) ([]Preview, error) {
	if version < 0 {
		return nil, &domain.ValidationError{Field: "version", Msg: "must be at least 1, or 0 for the active version"}
	}
	if version == 0 {
		info, err := a.Template(ctx, key)
		if err != nil {
			return nil, err
		}
		if info.ActiveVersion == 0 {
			return nil, &domain.ValidationError{Field: "version", Msg: "nothing is published yet; name a version"}
		}
		version = info.ActiveVersion
	}
	// Loading the version first means the renderer is only asked about sources
	// of a version that exists, which is what lets it cache their absence.
	srcs, err := a.store.VersionSources(ctx, key, version)
	if err != nil {
		return nil, fmt.Errorf("preview %q v%d: %w", key, version, err)
	}

	var out []Preview
	for _, ch := range domain.DeliverableChannels() {
		if !slices.ContainsFunc(srcs, func(s domain.TemplateSource) bool { return s.Channel == ch }) {
			continue
		}
		ref := domain.TemplateRef{Template: key, Version: version, Channel: ch, Locale: v.User.Locale}
		r, err := a.renderer.Render(ctx, ref, v)
		p := Preview{Channel: ch, Rendered: r}
		switch {
		case err == nil:
			p.Warnings = outputWarnings(ch, r)
		case isTemplateFault(err):
			p.Err = err.Error()
		default:
			return nil, fmt.Errorf("preview %s: %w", ref, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// isTemplateFault reports whether err is about the template or its data, as
// opposed to a failure to load it.
func isTemplateFault(err error) bool {
	var (
		tde *domain.TemplateDataError
		re  *RenderError
	)
	return errors.As(err, &tde) || errors.As(err, &re) || errors.Is(err, ErrNoTemplate)
}

func sortedCopy(s []string) []string {
	c := slices.Clone(s)
	slices.Sort(c)
	if c == nil {
		c = []string{}
	}
	return c
}
