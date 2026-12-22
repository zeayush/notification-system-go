package httpapi

import (
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/template"
)

// templateKeyRe matches the {key} path value before it reaches the service, so
// junk never reaches a query or a log line. The service applies the same rule
// when a template is created.
var templateKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

const (
	// maxSources bounds a version: three channels times a generous set of locales.
	maxSources = 64
	// publishEffectiveSeconds is how long other API replicas may keep serving
	// the previous version from their template catalog.
	publishEffectiveSeconds = int(template.CatalogTTL / time.Second)
)

// --- DTOs ---------------------------------------------------------------------

type createTemplateRequest struct {
	Key             string   `json:"key"`
	Category        string   `json:"category"`
	DefaultChannels []string `json:"default_channels"`
}

type createTemplateResponse struct {
	Key             string           `json:"key"`
	Category        string           `json:"category"`
	DefaultChannels []domain.Channel `json:"default_channels"`
}

type templateSourceRequest struct {
	Channel        string                       `json:"channel"`
	Locale         string                       `json:"locale"`
	Subject        string                       `json:"subject"`
	BodyText       string                       `json:"body_text"`
	BodyHTML       string                       `json:"body_html"`
	PushTitle      string                       `json:"push_title"`
	Link           string                       `json:"link"`
	ProviderParams map[string]map[string]string `json:"provider_params"`
	RequiredVars   []string                     `json:"required_vars"`
	OptionalVars   []string                     `json:"optional_vars"`
}

type createVersionRequest struct {
	Sources []templateSourceRequest `json:"sources"`
}

type warningResponse struct {
	Channel domain.Channel `json:"channel"`
	Locale  string         `json:"locale"`
	Code    string         `json:"code"`
	Message string         `json:"message"`
}

type createVersionResponse struct {
	Version  int               `json:"version"`
	Warnings []warningResponse `json:"warnings"`
}

type publishRequest struct {
	Version int `json:"version"`
}

type publishResponse struct {
	Key           string `json:"key"`
	ActiveVersion int    `json:"active_version"`
	// EffectiveWithinSeconds is how long API replicas may keep accepting sends
	// on the previous version (their template catalog's TTL).
	EffectiveWithinSeconds int `json:"effective_within_seconds"`
}

type templateResponse struct {
	Key             string           `json:"key"`
	Category        string           `json:"category"`
	DefaultChannels []domain.Channel `json:"default_channels"`
	ActiveVersion   int              `json:"active_version"` // 0: nothing published
	Versions        []int            `json:"versions"`
	CreatedAt       time.Time        `json:"created_at"`
}

type previewRequest struct {
	Version int            `json:"version"` // 0 or absent: the active version
	Locale  string         `json:"locale"`  // default en
	Data    map[string]any `json:"data"`
	User    struct {
		Name     string `json:"name"`
		Timezone string `json:"timezone"` // default Asia/Kolkata
	} `json:"user"`
}

type renderedResponse struct {
	Locale         string                       `json:"locale"`
	Subject        string                       `json:"subject,omitempty"`
	Text           string                       `json:"text,omitempty"`
	HTML           string                       `json:"html,omitempty"`
	Title          string                       `json:"title,omitempty"`
	Body           string                       `json:"body,omitempty"`
	Link           string                       `json:"link,omitempty"`
	ProviderParams map[string]map[string]string `json:"provider_params,omitempty"`
	Segments       int                          `json:"segments,omitempty"`
	Encoding       string                       `json:"encoding,omitempty"`
}

type previewChannelResponse struct {
	Channel  domain.Channel    `json:"channel"`
	Rendered *renderedResponse `json:"rendered,omitempty"` // absent when Error is set
	Warnings []warningResponse `json:"warnings"`
	Error    string            `json:"error,omitempty"`
}

type previewResponse struct {
	Key      string                   `json:"key"`
	Channels []previewChannelResponse `json:"channels"`
}

func (req templateSourceRequest) toSource() domain.TemplateSource {
	// Channel and locale are validated by the service, which names the
	// offending source by index.
	return domain.TemplateSource{
		TemplateRef:    domain.TemplateRef{Channel: domain.Channel(req.Channel), Locale: req.Locale},
		Subject:        req.Subject,
		BodyText:       req.BodyText,
		BodyHTML:       req.BodyHTML,
		PushTitle:      req.PushTitle,
		Link:           req.Link,
		ProviderParams: req.ProviderParams,
		RequiredVars:   req.RequiredVars,
		OptionalVars:   req.OptionalVars,
	}
}

func toWarnings(ws []template.Warning) []warningResponse {
	out := make([]warningResponse, len(ws)) // never null in JSON
	for i, w := range ws {
		out[i] = warningResponse{Channel: w.Channel, Locale: w.Locale, Code: w.Code, Message: w.Msg}
	}
	return out
}

func toRendered(ch domain.Channel, r template.Rendered) *renderedResponse {
	out := &renderedResponse{
		Locale: r.Locale, Subject: r.Subject, Text: r.Text, HTML: r.HTML,
		Title: r.Title, Body: r.Body, Link: r.Link, ProviderParams: r.ProviderParams,
	}
	if ch == domain.ChannelSMS {
		out.Segments, out.Encoding = r.Segments, r.Encoding.String()
	}
	return out
}

// templateKey returns the validated {key} path value.
func templateKey(r *http.Request) (string, error) {
	key := r.PathValue("key")
	if !templateKeyRe.MatchString(key) {
		return "", &domain.ValidationError{Field: "key", Msg: "template keys are lower_snake_case, at most 64 characters"}
	}
	return key, nil
}

// --- handlers -------------------------------------------------------------------

func (h *handlers) createTemplate(w http.ResponseWriter, r *http.Request) {
	var req createTemplateRequest
	if err := decodeStrict(r, &req); err != nil {
		h.errs.write(w, r, err)
		return
	}
	defaults := make([]domain.Channel, len(req.DefaultChannels))
	for i, name := range req.DefaultChannels {
		ch, err := domain.ParseChannel(name)
		if err != nil {
			h.errs.write(w, r, err)
			return
		}
		defaults[i] = ch
	}
	key, category := strings.TrimSpace(req.Key), strings.TrimSpace(req.Category)
	if err := h.templates.CreateTemplate(r.Context(), key, category, defaults); err != nil {
		h.errs.write(w, r, err)
		return
	}
	w.Header().Set("Location", "/v1/templates/"+key)
	writeJSON(w, http.StatusCreated, createTemplateResponse{Key: key, Category: category, DefaultChannels: defaults})
}

func (h *handlers) getTemplate(w http.ResponseWriter, r *http.Request) {
	key, err := templateKey(r)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	info, err := h.templates.Template(r.Context(), key)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	versions := info.Versions
	if versions == nil {
		versions = []int{}
	}
	writeJSON(w, http.StatusOK, templateResponse{
		Key: info.Key, Category: info.Category, DefaultChannels: info.DefaultChannels,
		ActiveVersion: info.ActiveVersion, Versions: versions, CreatedAt: info.CreatedAt,
	})
}

func (h *handlers) createVersion(w http.ResponseWriter, r *http.Request) {
	key, err := templateKey(r)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	var req createVersionRequest
	if err := decodeStrict(r, &req); err != nil {
		h.errs.write(w, r, err)
		return
	}
	if len(req.Sources) > maxSources {
		h.errs.write(w, r, &domain.ValidationError{Field: "sources", Msg: "at most 64 sources"})
		return
	}
	srcs := make([]domain.TemplateSource, len(req.Sources))
	for i, s := range req.Sources {
		srcs[i] = s.toSource()
	}
	version, warnings, err := h.templates.CreateVersion(r.Context(), key, srcs)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, createVersionResponse{Version: version, Warnings: toWarnings(warnings)})
}

func (h *handlers) publishTemplate(w http.ResponseWriter, r *http.Request) {
	key, err := templateKey(r)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	var req publishRequest
	if err := decodeStrict(r, &req); err != nil {
		h.errs.write(w, r, err)
		return
	}
	if err := h.templates.Publish(r.Context(), key, req.Version); err != nil {
		h.errs.write(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, publishResponse{
		Key: key, ActiveVersion: req.Version, EffectiveWithinSeconds: publishEffectiveSeconds,
	})
}

// previewTemplate renders every channel of a version with the given data. A
// channel that can't render (missing data, a bad value) reports it in its
// error field; the response is still 200, because showing what's wrong is the
// point of a preview.
func (h *handlers) previewTemplate(w http.ResponseWriter, r *http.Request) {
	key, err := templateKey(r)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	var req previewRequest
	if err := decodeStrict(r, &req); err != nil {
		h.errs.write(w, r, err)
		return
	}
	locale := strings.TrimSpace(req.Locale)
	if locale == "" {
		locale = domain.DefaultLocale
	}
	if !domain.ValidLocale(locale) {
		h.errs.write(w, r, &domain.ValidationError{Field: "locale", Msg: "must be a BCP 47 tag like en or en-IN"})
		return
	}
	tz := strings.TrimSpace(req.User.Timezone)
	if tz == "" {
		tz = "Asia/Kolkata"
	}
	if _, err := time.LoadLocation(tz); err != nil || tz == "Local" {
		h.errs.write(w, r, &domain.ValidationError{Field: "user.timezone", Msg: "must be an IANA zone like Asia/Kolkata"})
		return
	}

	previews, err := h.templates.Preview(r.Context(), key, req.Version, template.Vars{
		Data: req.Data,
		User: template.UserVars{Name: strings.TrimSpace(req.User.Name), Locale: locale, Timezone: tz},
		// No unsubscribe URL: a preview isn't sent to anyone.
		Meta: template.MetaVars{DeliveryID: "preview"},
	})
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	out := previewResponse{Key: key, Channels: make([]previewChannelResponse, len(previews))}
	for i, p := range previews {
		c := previewChannelResponse{Channel: p.Channel, Warnings: toWarnings(p.Warnings), Error: p.Err}
		if p.Err == "" {
			c.Rendered = toRendered(p.Channel, p.Rendered)
		}
		out.Channels[i] = c
	}
	writeJSON(w, http.StatusOK, out)
}
