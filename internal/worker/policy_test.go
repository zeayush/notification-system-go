package worker

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/provider"
)

var t0 = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

func claimedOn(ch domain.Channel, attempts, maxAttempts int) domain.ClaimedDelivery {
	return domain.ClaimedDelivery{
		Delivery: domain.Delivery{
			ID: uuid.Must(uuid.NewV7()), Channel: ch, Priority: domain.PriorityHigh, Status: domain.StatusSending,
			Address: "asha@example.com", Attempts: attempts, MaxAttempts: maxAttempts, CreatedAt: t0.Add(-time.Second),
		},
		StreamID: "1-0",
	}
}

func eventTypes(o domain.Outcome) []domain.EventType {
	out := make([]domain.EventType, len(o.Events))
	for i, e := range o.Events {
		out[i] = e.Type
	}
	return out
}

func sameTypes(a, b []domain.EventType) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestDecide(t *testing.T) {
	t.Parallel()
	half := func() float64 { return 0.5 }
	p := Policy{Base: 2 * time.Second, Cap: 10 * time.Minute, Rand: half}
	push := claimedOn(domain.ChannelPush, 1, 5)
	push.Devices = []domain.Device{{ID: uuid.Must(uuid.NewV7()), Token: "dead"}, {ID: uuid.Must(uuid.NewV7()), Token: "live"}}
	// Backoff for attempt 3 is 4s (0.5 × 2s·2²): one OTP expires before the
	// retry would run, the other after it.
	otpSoon, otpLater := claimedOn(domain.ChannelSMS, 3, 4), claimedOn(domain.ChannelSMS, 3, 4)
	soon, later := t0.Add(3*time.Second), t0.Add(5*time.Second)
	otpSoon.ExpiresAt, otpLater.ExpiresAt = &soon, &later
	deadDevice := []provider.DeviceResult{{Token: "dead", Err: provider.InvalidAddress("UNREGISTERED", nil)}, {Token: "live"}}

	tests := []struct {
		name     string
		d        domain.ClaimedDelivery
		res      provider.Result
		err      error
		next     domain.Status
		events   []domain.EventType
		tokens   int
		suppress bool
		lastErr  string
		retryAt  time.Time
	}{
		{
			name: "sent", d: claimedOn(domain.ChannelEmail, 1, 5), res: provider.Result{Provider: "sink", ProviderMsgID: "m1"},
			next: domain.StatusSent, events: []domain.EventType{domain.EventSent},
		},
		{
			name: "sent after failover", d: claimedOn(domain.ChannelSMS, 1, 4),
			res:  provider.Result{Provider: "twilio", ProviderMsgID: "SM1", FailoverFrom: "msg91"},
			next: domain.StatusSent, events: []domain.EventType{domain.EventSent, domain.EventFailover},
		},
		{
			name: "sent with one dead device", d: push, res: provider.Result{Provider: "fcm", Devices: deadDevice},
			next: domain.StatusSent, events: []domain.EventType{domain.EventTokenInvalidated, domain.EventSent}, tokens: 1,
		},
		{
			name: "permanent", d: claimedOn(domain.ChannelEmail, 1, 5), err: provider.Permanent("http_400", errors.New("bad")),
			next: domain.StatusFailed, events: []domain.EventType{domain.EventFailed}, lastErr: "http_400: bad",
		},
		{
			name: "invalid email address", d: claimedOn(domain.ChannelEmail, 1, 5), err: provider.InvalidAddress("smtp_550", nil),
			next: domain.StatusFailed, events: []domain.EventType{domain.EventFailed}, suppress: true, lastErr: "smtp_550",
		},
		{
			name: "every push device dead", d: push, res: provider.Result{Provider: "fcm", Devices: deadDevice[:1]},
			err:  provider.InvalidAddress("UNREGISTERED", nil),
			next: domain.StatusFailed, events: []domain.EventType{domain.EventTokenInvalidated, domain.EventFailed}, tokens: 1,
			lastErr: "UNREGISTERED",
		},
		{
			name: "retryable with attempts left", d: claimedOn(domain.ChannelEmail, 3, 5), err: provider.Retryable("http_503", 0, nil),
			next:    domain.StatusRetry, events: []domain.EventType{domain.EventAttemptFailed, domain.EventRetryScheduled},
			lastErr: "http_503", retryAt: t0.Add(4 * time.Second), // 0.5 × 2s·2²
		},
		{
			name: "unclassified error is retryable", d: claimedOn(domain.ChannelEmail, 1, 5), err: errors.New("boom"),
			next:    domain.StatusRetry, events: []domain.EventType{domain.EventAttemptFailed, domain.EventRetryScheduled},
			lastErr: "boom", retryAt: t0.Add(time.Second),
		},
		{
			name: "retry would run past expiry", d: otpSoon, err: provider.Retryable("http_503", 0, nil),
			next: domain.StatusExpired, events: []domain.EventType{domain.EventAttemptFailed, domain.EventExpired},
			lastErr: "http_503",
		},
		{
			name: "retry runs before expiry", d: otpLater, err: provider.Retryable("http_503", 0, nil),
			next:    domain.StatusRetry, events: []domain.EventType{domain.EventAttemptFailed, domain.EventRetryScheduled},
			lastErr: "http_503", retryAt: t0.Add(4 * time.Second),
		},
		{
			name: "retryable at max attempts", d: claimedOn(domain.ChannelEmail, 5, 5), err: provider.Retryable("http_503", 0, nil),
			next: domain.StatusFailed, events: []domain.EventType{domain.EventFailed}, lastErr: "max_attempts: http_503",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			o := p.Decide(tt.d, tt.res, tt.err, t0)
			if o.Next != tt.next {
				t.Fatalf("next = %s; want %s", o.Next, tt.next)
			}
			if o.DeliveryID != tt.d.ID || o.Attempt != tt.d.Attempts || o.StreamID != tt.d.StreamID || !o.CreatedAt.Equal(tt.d.CreatedAt) {
				t.Errorf("identity = %s/%d/%s; want %s/%d/%s (A1)", o.DeliveryID, o.Attempt, o.StreamID, tt.d.ID, tt.d.Attempts, tt.d.StreamID)
			}
			if got := eventTypes(o); !sameTypes(got, tt.events) {
				t.Errorf("events = %v; want %v", got, tt.events)
			}
			if len(o.DisableTokens) != tt.tokens || o.Suppress != tt.suppress || o.LastError != tt.lastErr {
				t.Errorf("tokens %v suppress %v lastErr %q; want %d, %v, %q", o.DisableTokens, o.Suppress, o.LastError, tt.tokens, tt.suppress, tt.lastErr)
			}
			if !tt.retryAt.IsZero() && !o.NextAttemptAt.Equal(tt.retryAt) {
				t.Errorf("retry at %v; want %v", o.NextAttemptAt, tt.retryAt)
			}
			for _, e := range o.Events {
				if e.Type == domain.EventTokenInvalidated && e.Meta["device_id"] != push.Devices[0].ID.String() {
					t.Errorf("token_invalidated meta = %v; want the dead device's ID", e.Meta)
				}
			}
		})
	}
}

func TestDecide_RetryAfterVersusBackoff(t *testing.T) {
	t.Parallel()
	p := Policy{Base: 2 * time.Second, Cap: 10 * time.Minute, Rand: func() float64 { return 0.999 }}
	d := claimedOn(domain.ChannelSMS, 1, 4) // backoff ceiling 2s

	if o := p.Decide(d, provider.Result{}, provider.Retryable("http_429", time.Minute, nil), t0); !o.NextAttemptAt.Equal(t0.Add(time.Minute)) {
		t.Errorf("a larger Retry-After must win: retry at %v", o.NextAttemptAt)
	}
	o := p.Decide(d, provider.Result{}, provider.Retryable("http_429", time.Millisecond, nil), t0)
	if want := t0.Add(time.Duration(0.999 * float64(2*time.Second))); !o.NextAttemptAt.Equal(want) {
		t.Errorf("a smaller Retry-After must lose: retry at %v; want %v", o.NextAttemptAt, want)
	}
}

func TestBackoff_NeverExceedsCap(t *testing.T) {
	t.Parallel()
	p := Policy{Base: 2 * time.Second, Cap: 10 * time.Minute, Rand: func() float64 { return 0.999 }}
	prev := time.Duration(0)
	for attempt := 0; attempt <= 100; attempt++ {
		d := p.backoff(attempt)
		if d < 0 || d > p.Cap {
			t.Fatalf("backoff(%d) = %v; want [0, %v]", attempt, d, p.Cap)
		}
		if d < prev {
			t.Fatalf("backoff(%d) = %v < backoff(%d) = %v: not monotone with fixed Rand", attempt, d, attempt-1, prev)
		}
		prev = d
	}
}

func FuzzBackoff(f *testing.F) {
	f.Add(1, int64(2*time.Second), int64(10*time.Minute), 0.5)
	f.Add(64, int64(1), int64(1), 0.999)
	f.Add(-3, int64(time.Hour), int64(time.Minute), 0.0)
	f.Fuzz(func(t *testing.T, attempt int, base, ceiling int64, r float64) {
		if r < 0 || r >= 1 || math.IsNaN(r) { // only [0, 1) is a valid Rand
			t.Skip()
		}
		p := Policy{Base: time.Duration(base), Cap: time.Duration(ceiling), Rand: func() float64 { return r }}
		d := p.backoff(attempt)
		if d < 0 || (p.Cap > 0 && d > p.Cap) {
			t.Fatalf("backoff(%d) with base %v cap %v = %v", attempt, p.Base, p.Cap, d)
		}
	})
}
