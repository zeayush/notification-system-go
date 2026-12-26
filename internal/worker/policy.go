package worker

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/provider"
)

// Policy maps a send result to the delivery's next state (PLAN §10 error
// table). It is pure: the time comes in, and randomness through Rand.
type Policy struct {
	// Base and Cap bound the full-jitter backoff: attempt n waits a random
	// delay in [0, min(Cap, Base·2^(n-1))).
	Base, Cap time.Duration
	// Rand returns a float in [0, 1). nil means math/rand/v2's Float64.
	Rand func() float64
}

// Decide maps a send result to an Outcome. d.Attempts already counts this
// attempt (the claim incremented it).
//
//	err == nil                       SENT; dead push tokens disabled; failover recorded
//	KindPermanent                    FAILED
//	KindInvalidAddress               FAILED; email/SMS address suppressed, push tokens disabled
//	KindRetryable, attempts left     RETRY at now + max(Retry-After, backoff)
//	  … but that is past expires_at  EXPIRED now
//	KindRetryable, none left         FAILED "max_attempts: …"
//
// A push sender may return per-device results alongside an error (all
// devices failed); dead tokens in them are disabled whatever the error.
func (p Policy) Decide(d domain.ClaimedDelivery, res provider.Result, err error, now time.Time) domain.Outcome {
	o := outcomeFor(d)
	o.Provider = res.Provider
	o.DisableTokens, o.Events = deadTokens(d, res.Devices, now)

	if err == nil {
		o.Next, o.ProviderMsgID = domain.StatusSent, res.ProviderMsgID
		meta := map[string]any{"attempt": d.Attempts}
		if len(res.Devices) > 0 {
			meta["devices"], meta["devices_failed"] = len(res.Devices), failedDevices(res.Devices)
		}
		o.Events = append(o.Events, domain.Event{Type: domain.EventSent, Provider: res.Provider, Meta: meta, At: now})
		if res.FailoverFrom != "" {
			o.Events = append(o.Events, domain.Event{
				Type: domain.EventFailover, Provider: res.Provider, Meta: map[string]any{"from": res.FailoverFrom}, At: now,
			})
		}
		return o
	}

	kind, retryAfter := provider.Classify(err)
	code := errCode(err)
	switch kind {
	case provider.KindPermanent:
		return failed(o, err.Error(), code, now)
	case provider.KindInvalidAddress:
		if d.Channel != domain.ChannelPush {
			o.Suppress = true
		}
		return failed(o, err.Error(), code, now)
	case provider.KindRetryable:
	}
	// Retryable, or a Kind added later and not handled above: retrying is the
	// safe default (Classify's rule 4).
	if d.Attempts >= d.MaxAttempts {
		return failed(o, "max_attempts: "+err.Error(), code, now)
	}
	delay := max(retryAfter, p.backoff(d.Attempts))
	if d.ExpiresAt != nil && now.Add(delay).After(*d.ExpiresAt) {
		// The retry would only be claimed to be expired: say so now, and keep
		// the dead work out of the queue (a 5-minute OTP failing at minute 4
		// is not retried at minute 7).
		o.Next, o.LastError = domain.StatusExpired, err.Error()
		o.Events = append(o.Events,
			domain.Event{
				Type: domain.EventAttemptFailed, Provider: res.Provider, At: now,
				Meta: map[string]any{"attempt": d.Attempts, "error": code},
			},
			domain.Event{
				Type: domain.EventExpired, Provider: res.Provider, At: now,
				Meta: map[string]any{"reason": "retry_past_expiry"},
			},
		)
		return o
	}
	o.Next, o.NextAttemptAt, o.LastError = domain.StatusRetry, now.Add(delay), err.Error()
	o.Events = append(o.Events,
		domain.Event{
			Type: domain.EventAttemptFailed, Provider: res.Provider, At: now,
			Meta: map[string]any{"attempt": d.Attempts, "error": code},
		},
		domain.Event{
			Type: domain.EventRetryScheduled, Provider: res.Provider, At: now,
			Meta: map[string]any{"attempt": d.Attempts + 1, "delay_ms": delay.Milliseconds()},
		},
	)
	return o
}

// backoff returns a full-jitter delay for attempt n (counting from 1): random
// in [0, min(Cap, Base·2^(n-1))). The comparison is done as Base ≤ Cap>>shift,
// never by computing Base<<shift, so no attempt number can overflow.
func (p Policy) backoff(attempt int) time.Duration {
	if p.Base <= 0 || p.Cap <= 0 {
		return 0
	}
	ceiling := p.Cap
	if shift := attempt - 1; shift < 63 {
		shift = max(shift, 0)
		if p.Base <= p.Cap>>shift {
			ceiling = p.Base << shift
		}
	}
	r := p.Rand
	if r == nil {
		r = rand.Float64
	}
	return time.Duration(r() * float64(ceiling))
}

// outcomeFor starts an outcome for d: the fencing token (A1), the stream
// entry to ack, and the creation time for the latency metric.
func outcomeFor(d domain.ClaimedDelivery) domain.Outcome {
	return domain.Outcome{DeliveryID: d.ID, Attempt: d.Attempts, StreamID: d.StreamID, CreatedAt: d.CreatedAt}
}

func failed(o domain.Outcome, lastErr, code string, now time.Time) domain.Outcome {
	o.Next, o.LastError = domain.StatusFailed, lastErr
	o.Events = append(o.Events, domain.Event{
		Type: domain.EventFailed, Provider: o.Provider, At: now, Meta: map[string]any{"error": code},
	})
	return o
}

// settle ends d without a send: SKIPPED with a reason, EXPIRED, or FAILED
// before reaching a provider (render or build errors).
func settle(d domain.ClaimedDelivery, next domain.Status, reason domain.SkipReason, lastErr string, now time.Time) domain.Outcome {
	o := outcomeFor(d)
	o.Next, o.SkipReason, o.LastError = next, reason, lastErr
	// Tagless: Status has many values and only three occur here, so a
	// `switch next` would have to list them all (exhaustive).
	var ev domain.Event
	switch { //nolint:staticcheck // QF1002: see above
	case next == domain.StatusSkipped:
		ev = domain.Event{Type: domain.EventSkipped, Meta: map[string]any{"reason": string(reason)}}
	case next == domain.StatusExpired:
		ev = domain.Event{Type: domain.EventExpired}
	default:
		// Meta gets the stage ("render", "build"), not the message, which is
		// stored scrubbed in last_error; event meta never holds free text (A12).
		stage, _, _ := strings.Cut(lastErr, ":")
		ev = domain.Event{Type: domain.EventFailed, Meta: map[string]any{"error": stage}}
	}
	ev.At = now
	o.Events = []domain.Event{ev}
	return o
}

// deadTokens returns the tokens the provider called invalid, and a
// token_invalidated event for each (with the device ID, never the token).
func deadTokens(d domain.ClaimedDelivery, results []provider.DeviceResult, now time.Time) ([]string, []domain.Event) {
	var (
		tokens []string
		events []domain.Event
	)
	for _, r := range results {
		if r.Err == nil {
			continue
		}
		if k, _ := provider.Classify(r.Err); k != provider.KindInvalidAddress {
			continue
		}
		tokens = append(tokens, r.Token)
		meta := map[string]any{"error": errCode(r.Err)}
		for _, dev := range d.Devices {
			if dev.Token == r.Token {
				meta["device_id"] = dev.ID.String()
				break
			}
		}
		events = append(events, domain.Event{Type: domain.EventTokenInvalidated, Meta: meta, At: now})
	}
	return tokens, events
}

func failedDevices(results []provider.DeviceResult) int {
	n := 0
	for _, r := range results {
		if r.Err != nil {
			n++
		}
	}
	return n
}

// errCode is a short, address-free description of err for event meta (A12):
// the provider's code if it gave one, otherwise a coarse category.
func errCode(err error) string {
	var (
		perr *provider.Error
		open *provider.OpenError
	)
	switch {
	case errors.As(err, &perr) && perr.Code != "":
		return perr.Code
	case errors.As(err, &open):
		return "circuit_open"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case provider.Ambiguous(err):
		return "connection"
	}
	return "error"
}
