package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
)

func TestClassify(t *testing.T) {
	t.Parallel()
	tests := []struct {
		err    error
		status int
		code   string
	}{
		{&domain.ValidationError{Field: "x", Msg: "bad"}, 400, "invalid_request"},
		{domain.NewTemplateDataError([]string{"name"}), 422, "template_data_invalid"},
		{&domain.InvalidRecipientError{Field: "phone", Msg: "bad"}, 422, "invalid_recipient"},
		{errUnauthorized, 401, "unauthorized"},
		{domain.ErrForbidden, 403, "forbidden"},
		{domain.ErrTemplateNotFound, 404, "template_not_found"},
		{domain.ErrNotFound, 404, "not_found"},
		{domain.ErrIdempotencyKeyReused, 422, "idempotency_key_reused"},
		{domain.ErrIdempotencyWindowExpired, 409, "idempotency_window_expired"},
		{domain.ErrConflict, 409, "conflict"},
		{domain.ErrUnavailable, 503, "unavailable"},
		{&http.MaxBytesError{Limit: 1}, 413, "request_too_large"},
		{fmt.Errorf("get user: %w", domain.ErrNotFound), 404, "not_found"},
		{errors.New("pq: relation does not exist"), 500, "internal"},
	}
	for _, tt := range tests {
		got := classify(tt.err)
		if got.status != tt.status || got.code != tt.code {
			t.Errorf("classify(%v) = %d %s; want %d %s", tt.err, got.status, got.code, tt.status, tt.code)
		}
	}
}

func TestErrorWriter_DoesNotLeakInternalErrors(t *testing.T) {
	t.Parallel()
	e := &errorWriter{log: slog.New(slog.DiscardHandler)}
	rec := httptest.NewRecorder()
	e.write(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), errors.New("secret table name"))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("body leaks the error: %s", rec.Body)
	}
	var body errorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Code != "internal" {
		t.Fatalf("body = %s (%v)", rec.Body, err)
	}
}

func TestErrorWriter_UnavailableSetsRetryAfter(t *testing.T) {
	t.Parallel()
	e := &errorWriter{log: slog.New(slog.DiscardHandler)}
	rec := httptest.NewRecorder()
	e.write(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), domain.ErrUnavailable)
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("503 without Retry-After")
	}
}
