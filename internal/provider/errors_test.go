package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"syscall"
	"testing"
	"time"
)

func TestClassify(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	tests := []struct {
		name  string
		err   error
		kind  Kind
		after time.Duration
	}{
		{"open breaker", &OpenError{Provider: "msg91", Remaining: 7 * time.Second}, KindRetryable, 7 * time.Second},
		{"retryable", Retryable("http_503", 3*time.Second, boom), KindRetryable, 3 * time.Second},
		{"permanent", Permanent("http_400", boom), KindPermanent, 0},
		{"invalid address", InvalidAddress("UNREGISTERED", nil), KindInvalidAddress, 0},
		{"wrapped", fmt.Errorf("send: %w", Permanent("smtp_554", boom)), KindPermanent, 0},
		{"deadline", context.DeadlineExceeded, KindRetryable, 0},
		{"reset", fmt.Errorf("write: %w", syscall.ECONNRESET), KindRetryable, 0},
		{"unknown", boom, KindRetryable, 0},
		// Failover joins both providers' errors: the first decides.
		{"joined: first retryable wins", errors.Join(Retryable("http_503", 0, nil), Permanent("http_400", nil)), KindRetryable, 0},
		{"joined: first permanent wins", errors.Join(Permanent("http_400", nil), Retryable("http_503", 0, nil)), KindPermanent, 0},
	}
	for _, tc := range tests {
		kind, after := Classify(tc.err)
		if kind != tc.kind || after != tc.after {
			t.Errorf("%s: Classify = %s, %v; want %s, %v", tc.name, kind, after, tc.kind, tc.after)
		}
	}
}

func TestAmbiguous(t *testing.T) {
	t.Parallel()
	for _, err := range []error{context.DeadlineExceeded, io.ErrUnexpectedEOF, fmt.Errorf("x: %w", syscall.ECONNRESET)} {
		if !Ambiguous(err) {
			t.Errorf("%v: not ambiguous", err)
		}
	}
	if Ambiguous(Permanent("http_400", nil)) {
		t.Error("a provider's refusal is not ambiguous")
	}
}

func TestFromHTTP(t *testing.T) {
	t.Parallel()
	hdr := func(v string) http.Header {
		h := http.Header{}
		if v != "" {
			h.Set("Retry-After", v)
		}
		return h
	}
	soon := time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat)
	tests := []struct {
		status   int
		retry    string
		kind     Kind
		minAfter time.Duration
		maxAfter time.Duration
	}{
		{400, "", KindPermanent, 0, 0},
		{401, "", KindPermanent, 0, 0},
		{404, "", KindPermanent, 0, 0},
		{408, "", KindRetryable, 0, 0},
		{429, "120", KindRetryable, 120 * time.Second, 120 * time.Second},
		{429, soon, KindRetryable, 85 * time.Second, 90 * time.Second},
		{500, "", KindRetryable, 0, 0},
		{503, "garbage", KindRetryable, 0, 0},
		{503, "-5", KindRetryable, 0, 0},
		{503, "99999999999", KindRetryable, time.Hour, time.Hour}, // capped, not overflowed
	}
	for _, tc := range tests {
		err := FromHTTP(tc.status, hdr(tc.retry), []byte(" provider said no "))
		var perr *Error
		if !errors.As(err, &perr) {
			t.Fatalf("%d: %T", tc.status, err)
		}
		if perr.Kind != tc.kind || perr.RetryAfter < tc.minAfter || perr.RetryAfter > tc.maxAfter {
			t.Errorf("%d %q: %s after %v; want %s in [%v, %v]", tc.status, tc.retry, perr.Kind, perr.RetryAfter,
				tc.kind, tc.minAfter, tc.maxAfter)
		}
		if want := fmt.Sprintf("http_%d: provider said no", tc.status); perr.Error() != want {
			t.Errorf("Error() = %q; want %q", perr.Error(), want)
		}
	}
}

type named string

func (n named) Name() string { return string(n) }
func (named) Send(context.Context, Message) (Result, error) {
	return Result{}, nil
}

type wrapper struct{ Sender }

func TestChainOrderAndName(t *testing.T) {
	t.Parallel()
	var order []string
	mw := func(tag string) Middleware {
		return func(s Sender) Sender {
			order = append(order, tag)
			return wrapper{s} // embeds: Name passes through
		}
	}
	s := Chain(named("sink"), mw("inner"), mw("outer"))
	if s.Name() != "sink" {
		t.Errorf("Name = %q; want the provider's", s.Name())
	}
	if len(order) != 2 || order[0] != "inner" || order[1] != "outer" {
		t.Errorf("wrap order = %v; want inner first", order)
	}
}
