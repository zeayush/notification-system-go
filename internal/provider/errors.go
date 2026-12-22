package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Kind is what a failed send means for the delivery. It is the only thing the
// retry policy looks at.
type Kind uint8

// Kinds.
const (
	// KindRetryable: try again later (timeouts, 5xx, 429, connection errors).
	KindRetryable Kind = iota
	// KindPermanent: the provider refused this message for good (4xx,
	// rejected content). Retrying would fail the same way.
	KindPermanent
	// KindInvalidAddress: the address or device token is dead. The delivery
	// fails and the address is suppressed (email, SMS) or the token disabled
	// (push), so later messages skip it.
	KindInvalidAddress
)

// String implements fmt.Stringer.
func (k Kind) String() string {
	switch k {
	case KindRetryable:
		return "retryable"
	case KindPermanent:
		return "permanent"
	case KindInvalidAddress:
		return "invalid_address"
	}
	return "unknown"
}

// Error is a classified provider failure.
type Error struct {
	Kind Kind
	// Code is short and from a closed set per provider ("http_503",
	// "UNREGISTERED", "smtp_550"); it is stored as last_error's prefix.
	Code string
	// RetryAfter is the provider's requested minimum delay (Retry-After).
	RetryAfter time.Duration
	Err        error
}

// Error implements error.
func (e *Error) Error() string {
	if e.Err == nil {
		return e.Code
	}
	return e.Code + ": " + e.Err.Error()
}

// Unwrap returns the underlying error.
func (e *Error) Unwrap() error { return e.Err }

// Retryable returns a retryable *Error.
func Retryable(code string, after time.Duration, err error) error {
	return &Error{Kind: KindRetryable, Code: code, RetryAfter: after, Err: err}
}

// Permanent returns a permanent *Error.
func Permanent(code string, err error) error {
	return &Error{Kind: KindPermanent, Code: code, Err: err}
}

// InvalidAddress returns an invalid-address *Error.
func InvalidAddress(code string, err error) error {
	return &Error{Kind: KindInvalidAddress, Code: code, Err: err}
}

// ErrUnsupported marks a Permanent error meaning "this provider can't send
// this message", not "this message is bad": MSG91 without a registered
// template for it. A failover tries its secondary on it; the breaker counts
// it as an answer.
var ErrUnsupported = errors.New("the provider can't send this message")

// OpenError is returned by the circuit breaker without calling the provider:
// it is open for Remaining.
type OpenError struct {
	Provider  string
	Remaining time.Duration
}

// Error implements error.
func (e *OpenError) Error() string {
	return fmt.Sprintf("%s: circuit open for %s", e.Provider, e.Remaining.Round(time.Millisecond))
}

// Classify maps err (non-nil) to a Kind and the minimum delay before a retry.
//
// Rules, in order:
//  1. *OpenError: retryable after the breaker's remaining open time.
//  2. *Error: its own Kind and RetryAfter. With errors.Join (failover), the
//     first *Error in the tree decides: "primary retryable, secondary
//     permanent" is retryable, which is right: both failed, try later.
//  3. Timeouts, cancellations, network errors, truncated responses and
//     connection resets: retryable. These are AMBIGUOUS. The provider may
//     have accepted the message before the connection died, so a retry may
//     deliver it twice (PLAN §22). That is the price of at-least-once; the
//     alternative is dropping messages the provider never saw.
//  4. Anything else: retryable. "Permanent" is a claim only the provider can
//     make; an unknown error from our side is assumed transient.
func Classify(err error) (Kind, time.Duration) {
	var (
		open *OpenError
		perr *Error
	)
	switch {
	case errors.As(err, &open):
		return KindRetryable, open.Remaining
	case errors.As(err, &perr):
		return perr.Kind, perr.RetryAfter
	}
	return KindRetryable, 0 // rules 3 and 4
}

// Ambiguous reports whether err is the kind of failure after which the
// provider may or may not have accepted the message (rule 3 of Classify).
// It doesn't change the decision; it is logged so duplicates can be traced.
func Ambiguous(err error) bool {
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.As(err, &netErr) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET)
}

// maxRetryAfter bounds a provider's Retry-After, so a hostile or buggy
// header can't park a delivery for a year.
const maxRetryAfter = time.Hour

// maxErrorBody bounds how much of a response body goes into an error.
const maxErrorBody = 256

// FromHTTP builds an error for a non-2xx response: 429 and 5xx are retryable
// and honour Retry-After (seconds or an HTTP date); 408 is retryable; every
// other 4xx is permanent. Code is "http_<status>".
func FromHTTP(status int, header http.Header, body []byte) error {
	code := "http_" + strconv.Itoa(status)
	var cause error
	if b := strings.TrimSpace(string(body)); b != "" {
		if len(b) > maxErrorBody {
			b = b[:maxErrorBody]
		}
		cause = errors.New(b)
	}
	switch {
	case status == http.StatusTooManyRequests || status >= http.StatusInternalServerError:
		return Retryable(code, retryAfter(header, time.Now()), cause)
	case status == http.StatusRequestTimeout:
		return Retryable(code, 0, cause)
	default:
		return Permanent(code, cause)
	}
}

// RetryAfter is the response's Retry-After as a delay, capped at an hour, or
// 0 if absent or unparsable. For senders that build their own errors.
func RetryAfter(h http.Header) time.Duration { return retryAfter(h, time.Now()) }

// retryAfter parses a Retry-After header: delay-seconds or an HTTP date.
// Anything unparsable is ignored (0), and the result is capped.
func retryAfter(h http.Header, now time.Time) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	var d time.Duration
	if secs, err := strconv.Atoi(v); err == nil {
		d = time.Duration(max(0, min(secs, int(maxRetryAfter/time.Second)))) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = t.Sub(now)
	}
	return max(0, min(d, maxRetryAfter))
}
