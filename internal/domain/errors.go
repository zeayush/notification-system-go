package domain

import (
	"errors"
	"slices"
	"strings"
)

// Sentinel errors that cross the service → HTTP boundary (PLAN §24.2). Check them
// with errors.Is; the store wraps them around the driver error it translated.
var (
	ErrNotFound             = errors.New("not found")
	ErrTemplateNotFound     = errors.New("template not found")
	ErrIdempotencyKeyReused = errors.New("idempotency key reused with a different body")
	// ErrIdempotencyWindowExpired: the same request was accepted, but so long
	// ago that retention has cleared its stored response, so it can't be
	// replayed. It was not sent again. Permanent for the client.
	ErrIdempotencyWindowExpired = errors.New("idempotency window expired: the original request was accepted, " +
		"but its response is no longer stored")
	ErrForbidden            = errors.New("forbidden")
	// ErrConflict is a uniqueness or state conflict, e.g. publishing a missing version.
	ErrConflict = errors.New("conflict")
	// ErrUnavailable means a dependency is down or saturated; the client should retry.
	ErrUnavailable = errors.New("unavailable")
)

// ValidationError is a malformed request (HTTP 400 invalid_request). Its message
// is safe to show to the client.
type ValidationError struct {
	Field string
	Msg   string
}

// Error implements error.
func (e *ValidationError) Error() string {
	if e.Field == "" {
		return e.Msg
	}
	return e.Field + ": " + e.Msg
}

// TemplateDataError lists template variables the request didn't supply
// (HTTP 422 template_data_invalid). Build it with NewTemplateDataError.
type TemplateDataError struct {
	// Missing is sorted, so the response body is deterministic.
	Missing []string
}

// NewTemplateDataError returns a TemplateDataError with a sorted copy of missing.
func NewTemplateDataError(missing []string) *TemplateDataError {
	m := slices.Clone(missing)
	slices.Sort(m)
	return &TemplateDataError{Missing: m}
}

// Error implements error.
func (e *TemplateDataError) Error() string {
	return "missing template data: " + strings.Join(e.Missing, ", ")
}

// InvalidRecipientError is a recipient address that can't be used
// (HTTP 422 invalid_recipient). Msg never contains the address itself.
type InvalidRecipientError struct {
	Field string
	Msg   string
}

// Error implements error.
func (e *InvalidRecipientError) Error() string {
	return e.Field + ": " + e.Msg
}
