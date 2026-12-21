package httpapi

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
)

func TestDecodeStrict(t *testing.T) {
	t.Parallel()
	type dto struct {
		Name string `json:"name"`
		N    int    `json:"n"`
	}
	tests := []struct {
		name      string
		body      string
		wantField string // "" and wantErr: any ValidationError
		wantErr   bool
	}{
		{"valid", `{"name":"a","n":1}`, "", false},
		{"trailing whitespace", "{\"name\":\"a\"}\n  ", "", false},
		{"empty", ``, "", true},
		{"unknown field", `{"name":"a","admin":true}`, "admin", true},
		{"trailing value", `{"name":"a"}{"name":"b"}`, "", true},
		{"wrong type", `{"n":"one"}`, "n", true},
		{"syntax", `{"name":}`, "", true},
		{"truncated", `{"name":"a"`, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(tt.body))
			var d dto
			err := decodeStrict(req, &d)
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("decodeStrict = %v", err)
				}
				return
			}
			var ve *domain.ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("decodeStrict = %v; want *ValidationError", err)
			}
			if tt.wantField != "" && ve.Field != tt.wantField {
				t.Fatalf("field = %q; want %q", ve.Field, tt.wantField)
			}
		})
	}
}

func TestDecodeStrict_OversizedBodyIs413(t *testing.T) {
	t.Parallel()
	body := `{"name":"` + strings.Repeat("a", 100) + `"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body))
	req.Body = http.MaxBytesReader(httptest.NewRecorder(), req.Body, 16)
	var d struct {
		Name string `json:"name"`
	}
	err := decodeStrict(req, &d)
	if got := classify(err).status; got != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d for %v; want 413", got, err)
	}
}

func TestWriteRawJSON_IsByteForByte(t *testing.T) {
	t.Parallel()
	body := []byte(`{"id":"x",  "deliveries":[]}`)
	rec := httptest.NewRecorder()
	writeRawJSON(rec, http.StatusAccepted, body)
	if rec.Body.String() != string(body) || rec.Code != http.StatusAccepted {
		t.Fatalf("got %d %q", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q", ct)
	}
}
