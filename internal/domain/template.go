package domain

import (
	"fmt"
	"time"
)

// Template value types live here, not in internal/template, because the store
// produces them and infrastructure must not import a service package.

// DefaultLocale is the locale every template falls back to.
const DefaultLocale = "en"

// TemplateRef identifies one source: a template version's text for one
// channel and locale. Versions are immutable, so a ref always names the same text.
type TemplateRef struct {
	Template string
	Version  int
	Channel  Channel
	Locale   string
}

// String returns key/vN/channel/locale, for logs and errors.
func (r TemplateRef) String() string {
	return fmt.Sprintf("%s/v%d/%s/%s", r.Template, r.Version, r.Channel, r.Locale)
}

// TemplateSource is one row of template_versions. Every text field is a Go
// template; BodyHTML is the content block of the shared email layout.
type TemplateSource struct {
	TemplateRef
	Subject   string // email
	BodyText  string // email text part | push body | SMS body
	BodyHTML  string // email: the layout's content block
	PushTitle string // push
	Link      string // push click-through / email call to action
	// ProviderParams are per-provider templated values, e.g.
	// {"msg91": {"template_id": "…", "var1": "{{.name}}"}}.
	ProviderParams map[string]map[string]string
	RequiredVars   []string
	OptionalVars   []string // A20: may be absent from the request data
}

// TemplateMeta is the accept-time view of a template's active version.
type TemplateMeta struct {
	Key             string
	Category        Category
	DefaultChannels []Channel
	ActiveVersion   int
	// Channels holds only channels that have a source in the active version.
	Channels map[Channel]TemplateChannelMeta
}

// TemplateChannelMeta describes one channel of a template version.
type TemplateChannelMeta struct {
	RequiredVars []string // identical across locales (enforced when a version is created)
	Locales      []string
}

// TemplateInfo is a template's admin view.
type TemplateInfo struct {
	Key             string
	Category        string
	DefaultChannels []Channel
	ActiveVersion   int   // 0: nothing published yet
	Versions        []int // ascending
	CreatedAt       time.Time
}
