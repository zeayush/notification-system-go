package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
)

func TestPutUser_NormalisesAndStores(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := h.do(t, http.MethodPut, "/v1/users/guest_42", h.sendKey,
		`{"name":" Asha ","email":"Asha@Example.com","phone":"098123 45678","timezone":"Asia/Kolkata","attrs":{"city":"BLR"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	stored := h.users.users["guest_42"]
	if stored.Name != "Asha" || stored.PhoneE164 != "+919812345678" || stored.Attrs["city"] != "BLR" {
		t.Fatalf("stored %+v", stored)
	}
	var resp userResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.ID != "guest_42" || resp.Phone != "+919812345678" {
		t.Fatalf("response %s (%v)", rec.Body, err)
	}
}

func TestPutUser_Validation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tests := []struct {
		name, path, body string
		status           int
		code             string
	}{
		{"bad user id", "/v1/users/bad%20id", `{}`, 400, "invalid_request"},
		{"too long user id", "/v1/users/" + strings.Repeat("a", 129), `{}`, 400, "invalid_request"},
		{"invalid phone", "/v1/users/u1", `{"phone":"12"}`, 422, "invalid_recipient"},
		{"invalid email", "/v1/users/u1", `{"email":"Asha <a@b.com>"}`, 422, "invalid_recipient"},
		{"bad timezone", "/v1/users/u1", `{"timezone":"Mars/Base"}`, 400, "invalid_request"},
		{"local timezone", "/v1/users/u1", `{"timezone":"Local"}`, 400, "invalid_request"},
		{"bad locale", "/v1/users/u1", `{"locale":"english please"}`, 400, "invalid_request"},
		{"unknown field", "/v1/users/u1", `{"nickname":"a"}`, 400, "invalid_request"},
		{"not json", "/v1/users/u1", `name=asha`, 400, "invalid_request"},
	}
	for _, tt := range tests {
		rec := h.do(t, http.MethodPut, tt.path, h.sendKey, tt.body)
		var body errorBody
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != tt.status || body.Code != tt.code {
			t.Errorf("%s: %d %s; want %d %s (%s)", tt.name, rec.Code, body.Code, tt.status, tt.code, rec.Body)
		}
		if body.RequestID == "" {
			t.Errorf("%s: error without request_id", tt.name)
		}
	}
	if len(h.users.users) != 0 {
		t.Fatal("an invalid request reached the store")
	}
}

func TestGetAndDeleteUser(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if rec := h.do(t, http.MethodGet, "/v1/users/u1", h.sendKey, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("get missing: %d", rec.Code)
	}
	h.users.users["u1"] = domain.User{ID: "u1"}
	if rec := h.do(t, http.MethodGet, "/v1/users/u1", h.sendKey, ""); rec.Code != http.StatusOK {
		t.Fatalf("get: %d", rec.Code)
	}
	if rec := h.do(t, http.MethodDelete, "/v1/users/u1", h.sendKey, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rec := h.do(t, http.MethodDelete, "/v1/users/u1", h.sendKey, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("delete again: %d", rec.Code)
	}
}

func TestRegisterDevice(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.users.users["u1"] = domain.User{ID: "u1"}
	if rec := h.do(t, http.MethodPost, "/v1/users/u1/devices", h.sendKey, `{"platform":"web","token":"tok"}`); rec.Code != http.StatusOK {
		t.Fatalf("register: %d %s", rec.Code, rec.Body)
	}
	if rec := h.do(t, http.MethodPost, "/v1/users/u1/devices", h.sendKey, `{"platform":"fax","token":"tok"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad platform: %d", rec.Code)
	}
	if rec := h.do(t, http.MethodPost, "/v1/users/u1/devices", h.sendKey, `{"platform":"web"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing token: %d", rec.Code)
	}
	if rec := h.do(t, http.MethodPost, "/v1/users/nobody/devices", h.sendKey, `{"platform":"ios","token":"t"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown user: %d", rec.Code)
	}
	if rec := h.do(t, http.MethodDelete, "/v1/users/u1/devices/tok", h.sendKey, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("remove: %d", rec.Code)
	}
}

func TestPreferences(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.users.users["u1"] = domain.User{ID: "u1"}

	rec := h.do(t, http.MethodPut, "/v1/users/u1/preferences", h.sendKey, `{"marketing":{"sms":true}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("put: %d %s", rec.Code, rec.Body)
	}
	var resp struct {
		Preferences map[string]map[string]bool `json:"preferences"`
		Mandatory   []string                   `json:"mandatory"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.Preferences["marketing"]["sms"] {
		t.Fatalf("response %s (%v)", rec.Body, err)
	}

	bad := map[string]string{
		"whatsapp has no preferences": `{"marketing":{"whatsapp":true}}`,
		"unknown channel":             `{"marketing":{"fax":true}}`,
		"bad category name":           `{"Marketing!":{"sms":true}}`,
		"mandatory category":          `{"security":{"sms":false}}`,
		"wrong value type":            `{"marketing":{"sms":"yes"}}`,
	}
	for name, body := range bad {
		if rec := h.do(t, http.MethodPut, "/v1/users/u1/preferences", h.sendKey, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d; want 400", name, rec.Code)
		}
	}
}
