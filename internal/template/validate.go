package template

import (
	"errors"
	"fmt"
	htmltemplate "html/template"
	"maps"
	"regexp"
	"slices"
	"strings"
	"text/template/parse"
	"unicode/utf8"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/smsenc"
)

var (
	// Variable names are field names in templates (.check_in), so they must be
	// identifiers; lower_snake_case keeps them identical to the hotel's JSON keys.
	varNameRe  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	localeRe   = regexp.MustCompile(`^[a-z]{2,3}(-[A-Z]{2})?$`)
	providerRe = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
)

// Lengths past which a source is legal but probably wrong (PLAN §12).
const (
	pushTitleMax   = 65  // runes; longer titles are truncated on most devices
	pushBodyMax    = 240 // runes; iOS shows about four lines
	smsSegmentsMax = 3   // each segment is billed separately
)

// channelFields says which fields a channel requires and which it ignores. An
// ignored field that is set is an error: the author expects it to show up.
var channelFields = map[domain.Channel]struct{ need, forbid []string }{
	domain.ChannelEmail: {need: []string{fieldSubject, fieldBodyText}, forbid: []string{fieldPushTitle}},
	domain.ChannelPush:  {need: []string{fieldPushTitle, fieldBodyText}, forbid: []string{fieldSubject, fieldBodyHTML}},
	domain.ChannelSMS: {
		need:   []string{fieldBodyText},
		forbid: []string{fieldSubject, fieldBodyHTML, fieldPushTitle, fieldLink},
	},
}

// Validate checks one source the way creating a version does and returns its
// warnings. An error is a *domain.ValidationError whose Field is the source
// field at fault.
//
// The checks, in order: shape (channel, locale, variable lists, which fields
// the channel uses), parsing, references (every variable used is declared;
// .user and .meta only by their known fields), and a render with placeholder
// data that estimates lengths and catches HTML escaping errors, which
// html/template only reports at execution.
func Validate(src domain.TemplateSource) ([]Warning, error) {
	if err := checkShape(src); err != nil {
		return nil, err
	}
	c, err := compile(src, Funcs())
	if err != nil {
		return nil, err
	}
	used, err := c.references()
	if err != nil {
		return nil, err
	}

	declared := make(map[string]bool, len(src.RequiredVars)+len(src.OptionalVars))
	for _, name := range slices.Concat(src.RequiredVars, src.OptionalVars) {
		declared[name] = true
	}
	var undeclared []string
	for name := range used {
		if !declared[name] {
			undeclared = append(undeclared, name)
		}
	}
	if len(undeclared) > 0 {
		slices.Sort(undeclared)
		return nil, &domain.ValidationError{
			Field: "required_vars",
			Msg:   "used but not declared (add to required_vars or optional_vars): " + strings.Join(undeclared, ", "),
		}
	}

	var ws []Warning
	for _, name := range slices.Concat(src.RequiredVars, src.OptionalVars) {
		if !used[name] {
			ws = append(ws, warn(src, WarnUnusedVar, name+" is declared but never used"))
		}
	}
	sample, err := sampleWarnings(src)
	if err != nil {
		return nil, err
	}
	return append(ws, sample...), nil
}

func checkShape(src domain.TemplateSource) error {
	fields, ok := channelFields[src.Channel]
	if !ok {
		return &domain.ValidationError{Field: "channel", Msg: fmt.Sprintf("%q is not a deliverable channel", truncate(32, string(src.Channel)))}
	}
	if !localeRe.MatchString(src.Locale) {
		return &domain.ValidationError{Field: "locale", Msg: "want a language code like en or hi-IN"}
	}
	if err := checkVars(src); err != nil {
		return err
	}

	values := make(map[string]string)
	for _, f := range sourceFields(src) {
		values[f.name] = f.text
	}
	for _, name := range fields.need {
		if strings.TrimSpace(values[name]) == "" {
			return &domain.ValidationError{Field: name, Msg: fmt.Sprintf("required for %s", src.Channel)}
		}
	}
	for _, name := range fields.forbid {
		if values[name] != "" {
			return &domain.ValidationError{Field: name, Msg: fmt.Sprintf("not used by %s; leave it empty", src.Channel)}
		}
	}
	for _, p := range slices.Sorted(maps.Keys(src.ProviderParams)) {
		if !providerRe.MatchString(p) {
			return &domain.ValidationError{Field: "provider_params", Msg: fmt.Sprintf("bad provider name %q", truncate(32, p))}
		}
		for _, k := range slices.Sorted(maps.Keys(src.ProviderParams[p])) {
			if !providerRe.MatchString(k) {
				return &domain.ValidationError{Field: "provider_params." + p, Msg: fmt.Sprintf("bad parameter name %q", truncate(32, k))}
			}
		}
	}
	return nil
}

func checkVars(src domain.TemplateSource) error {
	seen := make(map[string]string) // name → the list it was first seen in
	lists := []struct {
		field string
		names []string
	}{{"required_vars", src.RequiredVars}, {"optional_vars", src.OptionalVars}}
	for _, l := range lists {
		for _, name := range l.names {
			var msg string
			switch prev := seen[name]; {
			case !varNameRe.MatchString(name):
				msg = fmt.Sprintf("%q: want lower_snake_case, at most 64 characters", truncate(64, name))
			case reservedFields[name] != nil:
				msg = fmt.Sprintf("%q is reserved", name)
			case prev == l.field:
				msg = fmt.Sprintf("%q is listed twice", name)
			case prev != "":
				msg = fmt.Sprintf("%q is both required and optional", name)
			}
			if msg != "" {
				return &domain.ValidationError{Field: l.field, Msg: msg}
			}
			seen[name] = l.field
		}
	}
	return nil
}

// references returns the declared-variable names the source reads (.name,
// $.name, .name.sub). It fails on references it can't account for: .user and
// .meta fields that don't exist, and the whole data at once (., $, {{template}}),
// because those would read variables no declaration covers.
func (c *compiled) references() (map[string]bool, error) {
	used := make(map[string]bool)
	for _, name := range slices.Sorted(maps.Keys(c.fields)) {
		t := c.fields[name]
		if t.Tree == nil {
			continue
		}
		w := walker{field: name, used: used}
		w.list(t.Tree.Root, true)
		if w.err != nil {
			return nil, w.err
		}
	}
	return used, nil
}

// walker visits a parse tree tracking whether dot is still the top-level data:
// range and with rebind dot inside their bodies, but not in their else branches.
type walker struct {
	field string
	used  map[string]bool
	err   error
}

func (w *walker) list(l *parse.ListNode, top bool) {
	if l == nil {
		return
	}
	for _, n := range l.Nodes {
		w.node(n, top)
	}
}

func (w *walker) branch(b *parse.BranchNode, top, bodyTop bool) {
	w.node(b.Pipe, top)
	w.list(b.List, bodyTop)
	w.list(b.ElseList, top)
}

func (w *walker) node(n parse.Node, top bool) {
	switch n := n.(type) {
	case *parse.ActionNode:
		w.node(n.Pipe, top)
	case *parse.IfNode:
		w.branch(&n.BranchNode, top, top)
	case *parse.RangeNode:
		w.branch(&n.BranchNode, top, false)
	case *parse.WithNode:
		w.branch(&n.BranchNode, top, false)
	case *parse.PipeNode:
		if n == nil {
			return
		}
		for _, cmd := range n.Cmds {
			w.node(cmd, top)
		}
	case *parse.CommandNode:
		for _, arg := range n.Args {
			w.node(arg, top)
		}
	case *parse.ChainNode: // (pipeline).field reads whatever the pipeline reads
		w.node(n.Node, top)
	case *parse.FieldNode:
		if top {
			w.ref(n.Ident)
		}
	case *parse.VariableNode: // $ is always the top-level data; $x is a local
		if n.Ident[0] == "$" {
			if len(n.Ident) == 1 {
				w.fail("$ on its own is not allowed; reference variables by name, like $.reservation_id")
				return
			}
			w.ref(n.Ident[1:])
		}
	case *parse.DotNode:
		if top {
			w.fail("the whole data (.) can't be used; reference variables by name, like .reservation_id")
		}
	case *parse.TemplateNode:
		w.fail("{{template}} is not allowed")
	}
}

func (w *walker) ref(path []string) {
	name := path[0]
	sub, reserved := reservedFields[name]
	if !reserved {
		w.used[name] = true
		return
	}
	if len(path) != 2 || !slices.Contains(sub, path[1]) {
		w.fail(fmt.Sprintf(".%s: use one of .%s.%s", strings.Join(path, "."), name, strings.Join(sub, ", ."+name+".")))
	}
}

func (w *walker) fail(msg string) {
	if w.err == nil {
		w.err = &domain.ValidationError{Field: w.field, Msg: msg}
	}
}

// sampleWarnings renders src with placeholder data and lenient money and date,
// and warns about what the output suggests. Placeholder lengths are guesses, so
// a failed sample render is a warning too, except an HTML escaping error, which
// no data can fix.
func sampleWarnings(src domain.TemplateSource) ([]Warning, error) {
	c, err := compile(src, sampleFuncs())
	if err != nil {
		return nil, err
	}
	r, err := c.execute(sampleVars(src))
	if err != nil {
		var he *htmltemplate.Error
		if errors.As(err, &he) {
			return nil, &domain.ValidationError{Field: fieldBodyHTML, Msg: he.Error()}
		}
		return []Warning{warn(src, WarnSampleRender, "rendering with placeholder data failed: "+err.Error())}, nil
	}
	return outputWarnings(src.Channel, r), nil
}

// outputWarnings checks rendered output for lengths that cost money or get cut.
// Validation runs it on placeholder output, preview on the real thing.
func outputWarnings(ch domain.Channel, r Rendered) []Warning {
	w := func(code, msg string) Warning { return Warning{Channel: ch, Locale: r.Locale, Code: code, Msg: msg} }
	var ws []Warning
	switch ch {
	case domain.ChannelPush:
		if n := utf8.RuneCountInString(r.Title); n > pushTitleMax {
			ws = append(ws, w(WarnPushTitleLen, fmt.Sprintf("title is %d characters; devices cut it after about %d", n, pushTitleMax)))
		}
		if n := utf8.RuneCountInString(r.Body); n > pushBodyMax {
			ws = append(ws, w(WarnPushBodyLen, fmt.Sprintf("body is %d characters; devices cut it after about %d", n, pushBodyMax)))
		}
	case domain.ChannelSMS:
		if r.Segments > smsSegmentsMax {
			ws = append(ws, w(WarnSMSSegments, fmt.Sprintf("%d segments; each segment is billed", r.Segments)))
		}
		if r.Encoding == smsenc.UCS2 {
			ws = append(ws, w(WarnSMSUCS2,
				"a character outside GSM-7 (₹, an emoji, non-Latin script) cuts each segment from 160 to 70 characters; money takes \"Rs. \" as a symbol"))
		}
	case domain.ChannelEmail, domain.ChannelWhatsApp:
	}
	return ws
}

// sampleVars fills every declared variable, optional ones included, so lengths
// are estimated for the longest output.
func sampleVars(src domain.TemplateSource) Vars {
	data := make(map[string]any, len(src.RequiredVars)+len(src.OptionalVars))
	for _, name := range slices.Concat(src.RequiredVars, src.OptionalVars) {
		data[name] = samplePlaceholder(name)
	}
	return Vars{
		Data: data,
		User: UserVars{Name: "Aarav Sharma", Locale: src.Locale, Timezone: "Asia/Kolkata"},
		Meta: MetaVars{DeliveryID: "01900000-0000-7000-8000-000000000000", UnsubscribeURL: "https://example.com/u/xxxxxxxxxxxx"},
	}
}

// samplePlaceholder stands in for a variable's value: a URL for names that say
// they are one, so a link field still renders as a URL, and ten characters
// otherwise (about a reservation ID or a short name).
func samplePlaceholder(name string) string {
	if name == "link" || name == "url" || strings.HasSuffix(name, "_link") || strings.HasSuffix(name, "_url") {
		return "https://example.com/xxxxxxxxxxxx"
	}
	return "XXXXXXXXXX"
}

func warn(src domain.TemplateSource, code, msg string) Warning {
	return Warning{Channel: src.Channel, Locale: src.Locale, Code: code, Msg: msg}
}
