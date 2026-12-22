// Package template validates, compiles and renders notification templates
// (PLAN §12).
//
// A template key (booking_confirmed) has immutable versions; each version has
// one source per (channel, locale). Publishing sets the active version, and a
// notification pins the version it was accepted with. Text fields render with
// text/template; the email HTML renders with html/template inside a shared
// layout. Both fail on a missing key ("missingkey=error"); optional variables
// are declared, so they never miss (A20).
package template

import (
	"errors"
	"fmt"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/smsenc"
)

// Reserved top-level names a template can reference besides its declared variables.
const (
	VarUser = "user" // .user.name, .user.locale, .user.timezone
	VarMeta = "meta" // .meta.delivery_id, .meta.unsubscribe_url
)

// reservedFields are the sub-fields of the reserved names. Execution builds
// exactly these keys, so a template that validated can't miss one.
var reservedFields = map[string][]string{
	VarUser: {"name", "locale", "timezone"},
	VarMeta: {"delivery_id", "unsubscribe_url"},
}

// ErrNoTemplate means the version has no source for the channel in the
// requested locale or in English. The delivery is SKIPPED with no_template.
var ErrNoTemplate = errors.New("no template for channel")

// RenderError is a template that failed to execute against the data it was
// given: a value of the wrong type, a link that isn't a URL. It is permanent,
// because rendering is deterministic (A8): a retry fails the same way.
type RenderError struct {
	Ref   domain.TemplateRef
	Field string
	Err   error
}

// Error implements error.
func (e *RenderError) Error() string {
	return fmt.Sprintf("render %s %s: %v", e.Ref, e.Field, e.Err)
}

// Unwrap returns the underlying error.
func (e *RenderError) Unwrap() error { return e.Err }

// Vars is everything a render can see: Data at the top level, plus .user and
// .meta. It stays a struct, not a map, until execution, so it documents exactly
// what a template may reference.
type Vars struct {
	Data map[string]any
	User UserVars
	Meta MetaVars
}

// UserVars is the recipient as templates see it. Deliberately no address.
type UserVars struct {
	Name     string
	Locale   string
	Timezone string
}

// MetaVars is per-delivery system data.
type MetaVars struct {
	DeliveryID string
	// UnsubscribeURL is empty for mandatory categories, which hides the
	// layout's unsubscribe link.
	UnsubscribeURL string
}

// Rendered is the output for one channel. Which fields are set depends on it:
// email sets Subject, Text, HTML and Link; push sets Title, Body and Link; SMS
// sets Body, Segments and Encoding.
type Rendered struct {
	Locale         string // the locale actually rendered, after fallback
	Subject        string
	Text           string
	HTML           string
	Title          string
	Body           string
	Link           string
	ProviderParams map[string]map[string]string
	Segments       int
	Encoding       smsenc.Encoding
}

// Warning is something legal but probably wrong in a source, such as an SMS
// that needs four segments.
type Warning struct {
	Channel domain.Channel
	Locale  string
	Code    string
	Msg     string
}

// Warning codes.
const (
	WarnUnusedVar    = "unused_var"
	WarnPushTitleLen = "push_title_length"
	WarnPushBodyLen  = "push_body_length"
	WarnSMSSegments  = "sms_segments"
	WarnSMSUCS2      = "sms_ucs2"
	WarnSampleRender = "sample_render_failed"
)

// Preview is one channel's output in a template preview.
type Preview struct {
	Channel  domain.Channel
	Rendered Rendered
	// Warnings are about this output (segments, lengths), not placeholder data.
	Warnings []Warning
	// Err is this channel's render error (e.g. missing data). A preview reports
	// it per channel instead of failing, because showing what's wrong is the point.
	Err string
}
