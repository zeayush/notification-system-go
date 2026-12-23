package client

import (
	"errors"
	"fmt"
	"net/http"
	"time"
)

// ErrPermanent matches, through errors.Is, an *APIError that retrying won't
// fix: every 4xx except 429 Too Many Requests. That includes 409
// idempotency_window_expired: the key is older than the service keeps
// responses, so a retry can neither replay nor safely resend.
var ErrPermanent = errors.New("client: permanent error")

// APIError is a non-2xx answer from the service. Transport errors (DNS,
// connection refused, timeouts) are never an *APIError: they are returned
// wrapped, and are always worth retrying.
type APIError struct {
	Status    int    // HTTP status
	Code      string // the API's error code, e.g. "template_data_invalid"
	Message   string
	RequestID string // quote it when reporting a problem
	// RetryAfter is the Retry-After header of a 429 or 503: how long to wait
	// before retrying. Zero if absent.
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if e.Code == "" {
		return fmt.Sprintf("notify: %d: %s", e.Status, msg)
	}
	return fmt.Sprintf("notify: %d %s: %s", e.Status, e.Code, msg)
}

// Is reports whether target is ErrPermanent and e is permanent.
func (e *APIError) Is(target error) bool {
	return target == ErrPermanent && permanent(e.Status)
}

// Permanent reports whether retrying the request can't succeed.
func (e *APIError) Permanent() bool { return permanent(e.Status) }

func permanent(status int) bool {
	return status >= 400 && status < 500 && status != http.StatusTooManyRequests
}
