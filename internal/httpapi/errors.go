package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
)

// Errors that exist only at the HTTP layer.
var (
	errUnauthorized = errors.New("missing or invalid API key")
	errPanic        = errors.New("handler panic")

	// errUseBroadcastEndpoint: a broadcast's timeline would be a million rows;
	// its progress lives at /v1/broadcasts/{id}.
	errUseBroadcastEndpoint = errors.New("this is a broadcast; use GET /v1/broadcasts/{id}")
)

// errorBody is the one error envelope every endpoint uses.
type errorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id,omitempty"`
}

type apiError struct {
	status int
	code   string
	msg    string
}

// classify maps an error to its response (PLAN §15). Most specific first. The
// message of an unknown error is never sent: internals don't leak to clients.
func classify(err error) apiError {
	var (
		mbe *http.MaxBytesError
		ve  *domain.ValidationError
		tde *domain.TemplateDataError
		ire *domain.InvalidRecipientError
	)
	switch {
	case errors.As(err, &mbe):
		return apiError{http.StatusRequestEntityTooLarge, "request_too_large", "request body is too large"}
	case errors.As(err, &ve):
		return apiError{http.StatusBadRequest, "invalid_request", ve.Error()}
	case errors.As(err, &tde):
		return apiError{http.StatusUnprocessableEntity, "template_data_invalid", tde.Error()}
	case errors.As(err, &ire):
		return apiError{http.StatusUnprocessableEntity, "invalid_recipient", ire.Error()}
	case errors.Is(err, errUnauthorized):
		return apiError{http.StatusUnauthorized, "unauthorized", errUnauthorized.Error()}
	case errors.Is(err, errUseBroadcastEndpoint):
		return apiError{http.StatusConflict, "use_broadcast_endpoint", errUseBroadcastEndpoint.Error()}
	case errors.Is(err, domain.ErrForbidden):
		return apiError{http.StatusForbidden, "forbidden", "the API key lacks the scope for this operation"}
	case errors.Is(err, domain.ErrTemplateNotFound):
		return apiError{http.StatusNotFound, "template_not_found", "template not found"}
	case errors.Is(err, domain.ErrNotFound):
		return apiError{http.StatusNotFound, "not_found", "not found"}
	case errors.Is(err, domain.ErrIdempotencyKeyReused):
		return apiError{http.StatusUnprocessableEntity, "idempotency_key_reused", domain.ErrIdempotencyKeyReused.Error()}
	case errors.Is(err, domain.ErrIdempotencyWindowExpired):
		return apiError{http.StatusConflict, "idempotency_window_expired", domain.ErrIdempotencyWindowExpired.Error()}
	case errors.Is(err, domain.ErrConflict):
		return apiError{http.StatusConflict, "conflict", "conflict"}
	case errors.Is(err, domain.ErrUnavailable), errors.Is(err, context.DeadlineExceeded):
		return apiError{http.StatusServiceUnavailable, "unavailable", "temporarily unavailable; retry with the same idempotency key"}
	}
	return apiError{http.StatusInternalServerError, "internal", "internal error"}
}

// errorWriter is the only place that turns errors into HTTP responses.
type errorWriter struct {
	log *slog.Logger
}

// write sends the error envelope for err. Server-side failures are logged here,
// once, with the request ID; client errors are not (the access log has them).
func (e *errorWriter) write(w http.ResponseWriter, r *http.Request, err error) {
	ae := classify(err)
	id := requestIDFrom(r.Context())
	switch {
	case ae.status == http.StatusServiceUnavailable:
		w.Header().Set("Retry-After", "1")
		e.log.WarnContext(r.Context(), "dependency unavailable", slog.String(logging.KeyRequestID, id), logging.Err(err))
	case ae.status >= http.StatusInternalServerError:
		e.log.ErrorContext(r.Context(), "request failed", slog.String(logging.KeyRequestID, id), logging.Err(err))
	case ae.status == http.StatusUnauthorized:
		w.Header().Set("WWW-Authenticate", `Bearer realm="notify"`)
	}
	writeJSON(w, ae.status, errorBody{Code: ae.code, Message: ae.msg, RequestID: id})
}
