package template

import (
	_ "embed"
	"errors"
	"fmt"
	htmltemplate "html/template"
	"maps"
	"net/url"
	"slices"
	"strings"
	texttemplate "text/template"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/smsenc"
)

// API names of a source's fields. They name the parsed templates too, so a
// parse error already says which field it is in.
const (
	fieldSubject   = "subject"
	fieldBodyText  = "body_text"
	fieldBodyHTML  = "body_html"
	fieldPushTitle = "push_title"
	fieldLink      = "link"
)

func paramField(provider, name string) string {
	return "provider_params." + provider + "." + name
}

//go:embed layouts/base.html
var baseLayout string

// base is the email layout. It is only ever cloned, never executed: html/template
// refuses to clone a template after it has run.
var base = htmltemplate.Must(htmltemplate.New("base").
	Option("missingkey=error").Funcs(Funcs()).Parse(baseLayout))

// compiled is a parsed source, ready to execute. It is immutable after compile
// and safe for concurrent use.
type compiled struct {
	src domain.TemplateSource
	// fields holds every non-empty field parsed as a text template, keyed by
	// field name. body_html is here too: its text parse is what references()
	// walks, while html is what executes.
	fields map[string]*texttemplate.Template
	html   *htmltemplate.Template // nil without body_html
}

type field struct{ name, text string }

// sourceFields lists src's template fields in a fixed order, so errors are
// deterministic.
func sourceFields(src domain.TemplateSource) []field {
	fs := []field{
		{fieldSubject, src.Subject},
		{fieldPushTitle, src.PushTitle},
		{fieldBodyText, src.BodyText},
		{fieldBodyHTML, src.BodyHTML},
		{fieldLink, src.Link},
	}
	for _, p := range slices.Sorted(maps.Keys(src.ProviderParams)) {
		for _, k := range slices.Sorted(maps.Keys(src.ProviderParams[p])) {
			fs = append(fs, field{paramField(p, k), src.ProviderParams[p][k]})
		}
	}
	return fs
}

// compile parses every field of src with funcs. Parse failures are
// *domain.ValidationError naming the field.
func compile(src domain.TemplateSource, funcs map[string]any) (*compiled, error) {
	c := &compiled{src: src, fields: make(map[string]*texttemplate.Template)}
	for _, f := range sourceFields(src) {
		if f.text == "" {
			continue
		}
		t, err := parseField(f.name, f.text, funcs)
		if err != nil {
			return nil, err
		}
		c.fields[f.name] = t
	}
	if src.BodyHTML != "" {
		h, err := compileHTML(src.Subject, src.BodyHTML, funcs)
		if err != nil {
			return nil, err
		}
		c.html = h
	}
	return c, nil
}

// parseField parses one field as a standalone text template. It rejects define
// and block: in the email HTML they could replace the layout's own blocks, and
// nowhere do they buy anything a single field needs.
func parseField(name, text string, funcs map[string]any) (*texttemplate.Template, error) {
	t, err := texttemplate.New(name).Option("missingkey=error").Funcs(funcs).Parse(text)
	if err != nil {
		return nil, &domain.ValidationError{Field: name, Msg: err.Error()}
	}
	for _, assoc := range t.Templates() {
		if assoc.Name() != name {
			return nil, &domain.ValidationError{Field: name, Msg: "define and block are not allowed"}
		}
	}
	return t, nil
}

// compileHTML puts the subject and body into a copy of the layout's "title" and
// "content" blocks. The author writes a fragment, not a {{define}}.
func compileHTML(subject, body string, funcs map[string]any) (*htmltemplate.Template, error) {
	h, err := base.Clone()
	if err != nil {
		return nil, fmt.Errorf("clone layout: %w", err) // only if base was executed: a bug
	}
	h.Funcs(funcs).Option("missingkey=error")
	if _, err := h.New("title").Parse(subject); err != nil {
		return nil, &domain.ValidationError{Field: fieldSubject, Msg: err.Error()}
	}
	if _, err := h.New("content").Parse(body); err != nil {
		return nil, &domain.ValidationError{Field: fieldBodyHTML, Msg: err.Error()}
	}
	return h, nil
}

// execute renders the source for v. Errors: *domain.TemplateDataError when a
// required variable is missing, *RenderError for anything the template or data
// gets wrong at execution.
func (c *compiled) execute(v Vars) (Rendered, error) {
	data, err := c.data(v)
	if err != nil {
		return Rendered{}, err
	}
	ex := executor{ref: c.src.TemplateRef, fields: c.fields, data: data}
	r := Rendered{Locale: c.src.Locale}

	switch c.src.Channel {
	case domain.ChannelEmail:
		r.Subject = oneLine(ex.run(fieldSubject))
		r.Text = strings.TrimSpace(ex.run(fieldBodyText))
		r.HTML = ex.runHTML(c.html)
		r.Link = strings.TrimSpace(ex.run(fieldLink))
		ex.nonEmpty(fieldSubject, r.Subject)
		ex.nonEmpty(fieldBodyText, r.Text)
	case domain.ChannelPush:
		r.Title = oneLine(ex.run(fieldPushTitle))
		r.Body = strings.TrimSpace(ex.run(fieldBodyText))
		r.Link = strings.TrimSpace(ex.run(fieldLink))
		ex.nonEmpty(fieldPushTitle, r.Title)
		ex.nonEmpty(fieldBodyText, r.Body)
	case domain.ChannelSMS:
		r.Body = strings.TrimSpace(ex.run(fieldBodyText))
		r.Encoding, _, r.Segments = smsenc.Count(r.Body)
		ex.nonEmpty(fieldBodyText, r.Body)
	case domain.ChannelWhatsApp:
		// Never stored: validation accepts deliverable channels only.
	}
	if r.Link != "" && !isWebURL(r.Link) {
		ex.fail(fieldLink, errors.New("not an absolute http(s) URL"))
	}

	for p, params := range c.src.ProviderParams {
		out := make(map[string]string, len(params))
		for k := range params {
			out[k] = strings.TrimSpace(ex.run(paramField(p, k)))
		}
		if r.ProviderParams == nil {
			r.ProviderParams = make(map[string]map[string]string, len(c.src.ProviderParams))
		}
		r.ProviderParams[p] = out
	}

	if ex.err != nil {
		return Rendered{}, ex.err
	}
	return r, nil
}

// data builds the execution data. A required variable that is absent or null is
// missing; an optional one becomes "" so it prints nothing instead of
// "<no value>" and never trips missingkey=error (A20).
func (c *compiled) data(v Vars) (map[string]any, error) {
	var missing []string
	for _, name := range c.src.RequiredVars {
		if v.Data[name] == nil {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, domain.NewTemplateDataError(missing)
	}

	d := make(map[string]any, len(v.Data)+len(c.src.OptionalVars)+2)
	maps.Copy(d, v.Data)
	for _, name := range c.src.OptionalVars {
		if d[name] == nil {
			d[name] = ""
		}
	}
	// Set last, so request data can't shadow them. Keys match reservedFields.
	d[VarUser] = map[string]any{"name": v.User.Name, "locale": v.User.Locale, "timezone": v.User.Timezone}
	d[VarMeta] = map[string]any{"delivery_id": v.Meta.DeliveryID, "unsubscribe_url": v.Meta.UnsubscribeURL}
	return d, nil
}

// executor runs a source's fields and keeps the first error, so execute reads
// as a list of fields rather than a ladder of error checks.
type executor struct {
	ref    domain.TemplateRef
	fields map[string]*texttemplate.Template
	data   map[string]any
	err    error
}

func (e *executor) run(name string) string {
	t := e.fields[name]
	if t == nil || e.err != nil {
		return ""
	}
	var b strings.Builder
	if err := t.Execute(&b, e.data); err != nil {
		e.fail(name, err)
		return ""
	}
	return b.String()
}

func (e *executor) runHTML(h *htmltemplate.Template) string {
	if h == nil || e.err != nil {
		return ""
	}
	var b strings.Builder
	if err := h.Execute(&b, e.data); err != nil {
		e.fail(fieldBodyHTML, err)
		return ""
	}
	return b.String()
}

func (e *executor) nonEmpty(name, out string) {
	if out == "" {
		e.fail(name, errors.New("rendered empty"))
	}
}

func (e *executor) fail(name string, err error) {
	if e.err == nil {
		e.err = &RenderError{Ref: e.ref, Field: name, Err: err}
	}
}

// oneLine collapses all whitespace, newlines included, to single spaces: a
// subject or push title is one line, and a newline in an email subject is a
// header injection.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func isWebURL(s string) bool {
	if strings.ContainsAny(s, " \t\r\n") {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}
