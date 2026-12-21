package httpapi

import (
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/phone"
)

// handlers holds what the route handlers need. Handlers stay thin: decode,
// validate the shape, call the store or a service, encode.
type handlers struct {
	users       UserStore
	errs        *errorWriter
	phoneRegion string

	ready     func() bool
	pingPG    PingFunc
	pingRedis PingFunc
}

// Input limits. User IDs come from the caller and end up in logs, Redis keys
// and URLs, so they are constrained to a safe alphabet.
var (
	userIDRe   = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
	localeRe   = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)
	categoryRe = regexp.MustCompile(`^[a-z_]{1,32}$`)
)

const (
	maxNameLen     = 200
	maxEmailLen    = 254
	maxAttrs       = 32
	maxAttrKeyLen  = 64
	maxAttrValLen  = 256
	maxTokenLen    = 4096
	maxCategories  = 16
	maxLocaleBytes = 35
)

// --- DTOs ---------------------------------------------------------------------

type userRequest struct {
	Name     string            `json:"name"`
	Email    string            `json:"email"`
	Phone    string            `json:"phone"`
	Locale   string            `json:"locale"`
	Timezone string            `json:"timezone"`
	Attrs    map[string]string `json:"attrs"`
}

type userResponse struct {
	ID        string            `json:"id"`
	Name      string            `json:"name,omitempty"`
	Email     string            `json:"email,omitempty"`
	Phone     string            `json:"phone,omitempty"`
	Locale    string            `json:"locale"`
	Timezone  string            `json:"timezone"`
	Attrs     map[string]string `json:"attrs"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
}

type deviceRequest struct {
	Platform string `json:"platform"`
	Token    string `json:"token"`
}

type deviceResponse struct {
	ID       string `json:"id"`
	Platform string `json:"platform"`
}

type preferencesResponse struct {
	UserID      string                             `json:"user_id"`
	Preferences map[string]map[domain.Channel]bool `json:"preferences"`
	Mandatory   []string                           `json:"mandatory"`
}

// toUser does syntactic validation; empty fields mean "keep the stored value".
func (req userRequest) toUser(id, region string) (domain.User, error) {
	u := domain.User{
		ID:       id,
		Name:     strings.TrimSpace(req.Name),
		Locale:   strings.TrimSpace(req.Locale),
		Timezone: strings.TrimSpace(req.Timezone),
		Attrs:    req.Attrs,
	}
	if len(u.Name) > maxNameLen {
		return domain.User{}, &domain.ValidationError{Field: "name", Msg: "at most 200 bytes"}
	}
	if e := strings.TrimSpace(req.Email); e != "" {
		if !validEmail(e) {
			return domain.User{}, &domain.InvalidRecipientError{Field: "email", Msg: "not a valid email address"}
		}
		u.Email = e
	}
	if p := strings.TrimSpace(req.Phone); p != "" {
		e164, err := phone.Normalize(p, region)
		if err != nil {
			return domain.User{}, &domain.InvalidRecipientError{Field: "phone", Msg: "not a valid phone number"}
		}
		u.PhoneE164 = e164
	}
	if u.Locale != "" && (len(u.Locale) > maxLocaleBytes || !localeRe.MatchString(u.Locale)) {
		return domain.User{}, &domain.ValidationError{Field: "locale", Msg: "must be a BCP 47 tag like en or en-IN"}
	}
	if u.Timezone != "" {
		// "Local" would mean the server's zone; LoadLocation rejects ".." paths.
		if _, err := time.LoadLocation(u.Timezone); err != nil || u.Timezone == "Local" {
			return domain.User{}, &domain.ValidationError{Field: "timezone", Msg: "must be an IANA zone like Asia/Kolkata"}
		}
	}
	if err := validateAttrs(u.Attrs); err != nil {
		return domain.User{}, err
	}
	return u, nil
}

// validEmail accepts a bare address (no display name, no comments).
func validEmail(s string) bool {
	if len(s) > maxEmailLen {
		return false
	}
	a, err := mail.ParseAddress(s)
	return err == nil && a.Name == "" && a.Address == s
}

func validateAttrs(attrs map[string]string) error {
	if len(attrs) > maxAttrs {
		return &domain.ValidationError{Field: "attrs", Msg: "at most 32 attributes"}
	}
	for k, v := range attrs {
		if k == "" || len(k) > maxAttrKeyLen || len(v) > maxAttrValLen {
			return &domain.ValidationError{Field: "attrs", Msg: "keys 1–64 bytes, values at most 256 bytes"}
		}
	}
	return nil
}

func toUserResponse(u domain.User) userResponse {
	attrs := u.Attrs
	if attrs == nil {
		attrs = map[string]string{}
	}
	return userResponse{
		ID: u.ID, Name: u.Name, Email: u.Email, Phone: u.PhoneE164,
		Locale: u.Locale, Timezone: u.Timezone, Attrs: attrs,
		CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt,
	}
}

// toPreferences validates category names and channels. Only deliverable
// channels have preferences.
func toPreferences(req map[string]map[string]bool) (domain.Preferences, error) {
	if len(req) > maxCategories {
		return nil, &domain.ValidationError{Msg: "too many categories"}
	}
	out := make(domain.Preferences, len(req))
	for category, channels := range req {
		if !categoryRe.MatchString(category) {
			return nil, &domain.ValidationError{Field: "category", Msg: "must be lower-case letters and underscores"}
		}
		out[category] = make(map[domain.Channel]bool, len(channels))
		for name, enabled := range channels {
			ch, err := domain.ParseChannel(name)
			if err != nil {
				return nil, err
			}
			if !ch.Deliverable() {
				return nil, &domain.ValidationError{Field: category, Msg: "channel " + name + " has no preferences"}
			}
			out[category][ch] = enabled
		}
	}
	return out, nil
}

// userID returns the validated {id} path value.
func userID(r *http.Request) (string, error) {
	id := r.PathValue("id")
	if !userIDRe.MatchString(id) {
		return "", &domain.ValidationError{Field: "id", Msg: "user IDs are 1–128 characters of A-Z a-z 0-9 _ . : -"}
	}
	return id, nil
}

// --- handlers -------------------------------------------------------------------

func (h *handlers) putUser(w http.ResponseWriter, r *http.Request) {
	id, err := userID(r)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	var req userRequest
	if err := decodeStrict(r, &req); err != nil {
		h.errs.write(w, r, err)
		return
	}
	u, err := req.toUser(id, h.phoneRegion)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	if u, err = h.users.UpsertUser(r.Context(), u); err != nil {
		h.errs.write(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toUserResponse(u))
}

func (h *handlers) getUser(w http.ResponseWriter, r *http.Request) {
	id, err := userID(r)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	u, err := h.users.GetUser(r.Context(), id)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toUserResponse(u))
}

// deleteUser removes contact data and devices and keeps the anonymised delivery
// history (A12).
func (h *handlers) deleteUser(w http.ResponseWriter, r *http.Request) {
	id, err := userID(r)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	if err := h.users.DeleteUser(r.Context(), id); err != nil {
		h.errs.write(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) registerDevice(w http.ResponseWriter, r *http.Request) {
	id, err := userID(r)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	var req deviceRequest
	if err := decodeStrict(r, &req); err != nil {
		h.errs.write(w, r, err)
		return
	}
	d, err := req.toDevice(id)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	if d, err = h.users.RegisterDevice(r.Context(), d); err != nil {
		h.errs.write(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, deviceResponse{ID: d.ID.String(), Platform: string(d.Platform)})
}

func (req deviceRequest) toDevice(userID string) (domain.Device, error) {
	p, err := domain.ParsePlatform(req.Platform)
	if err != nil {
		return domain.Device{}, err
	}
	if req.Token == "" || len(req.Token) > maxTokenLen {
		return domain.Device{}, &domain.ValidationError{Field: "token", Msg: "required, at most 4096 bytes"}
	}
	return domain.Device{UserID: userID, Platform: p, Token: req.Token}, nil
}

func (h *handlers) removeDevice(w http.ResponseWriter, r *http.Request) {
	id, err := userID(r)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	if err := h.users.RemoveDevice(r.Context(), id, r.PathValue("token")); err != nil {
		h.errs.write(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) getPreferences(w http.ResponseWriter, r *http.Request) {
	id, err := userID(r)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	h.writePreferences(w, r, id)
}

// putPreferences stores overrides ({"marketing":{"sms":false}}) and returns the
// effective preferences, as GET does.
func (h *handlers) putPreferences(w http.ResponseWriter, r *http.Request) {
	id, err := userID(r)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	var req map[string]map[string]bool
	if err := decodeStrict(r, &req); err != nil {
		h.errs.write(w, r, err)
		return
	}
	p, err := toPreferences(req)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	if err := h.users.SetPreferences(r.Context(), id, p); err != nil {
		h.errs.write(w, r, err)
		return
	}
	h.writePreferences(w, r, id)
}

func (h *handlers) writePreferences(w http.ResponseWriter, r *http.Request, id string) {
	p, err := h.users.GetPreferences(r.Context(), id)
	if err != nil {
		h.errs.write(w, r, err)
		return
	}
	mandatory := p.Mandatory
	if mandatory == nil {
		mandatory = []string{}
	}
	writeJSON(w, http.StatusOK, preferencesResponse{UserID: id, Preferences: p.Values, Mandatory: mandatory})
}
