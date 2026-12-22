// Package provider is the contract between the worker and the outside world
// (PLAN §11, §24.5): a Message in, a Result or a classified Error out.
//
// Every channel client (sink, SMTP, FCM, MSG91, Twilio) implements Sender, and
// every cross-cutting concern (breaker, rate limit, chaos, failover) is a
// Middleware that wraps one. The worker sees one Sender per channel, already
// decorated, and never knows which provider it is talking to.
package provider

import (
	"context"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Message is one delivery, ready to send. Exactly one of Email, Push and SMS
// is set, matching Channel.
type Message struct {
	DeliveryID string
	Channel    domain.Channel
	Priority   domain.Priority
	Email      *EmailContent
	Push       *PushContent
	SMS        *SMSContent
	// ExpiresAt is the notification's expiry, if any. Providers with a TTL
	// (FCM) use it so a late message isn't shown after it stopped mattering.
	ExpiresAt *time.Time
}

// EmailContent is a rendered email.
type EmailContent struct {
	To, Subject, Text, HTML string
	Headers                 map[string]string // List-Unsubscribe and friends (Day 5)
}

// PushContent is a rendered push notification and the devices to send it to.
type PushContent struct {
	Devices     []domain.Device
	Title, Body string
	Link        string
	Data        map[string]string
	TTL         time.Duration // 0: the provider's default
}

// SMSContent is a rendered SMS.
type SMSContent struct {
	To   string // E.164
	Body string // for providers that take text (Twilio)
	// ProviderParams is for providers that render themselves from registered
	// templates (MSG91's flow variables), keyed by provider name.
	ProviderParams map[string]map[string]string
}

// DeviceResult is one push device's outcome.
type DeviceResult struct {
	Token string
	Err   error // nil: accepted
}

// Result is a successful send.
type Result struct {
	Provider      string // the provider that actually sent it (failover is visible)
	ProviderMsgID string // for matching delivery receipts
	Devices       []DeviceResult
	// FailoverFrom names the provider that failed before this one succeeded
	// (internal/channel/sms/failover.go, Day 7).
	FailoverFrom string
}

// Sender sends one message.
//
// Send returns a nil error only if the provider accepted the message. Any
// error should be, or wrap, an *Error or *OpenError so the retry policy can
// classify it; anything else is treated as retryable (see Classify).
type Sender interface {
	// Name is the provider's configured name ("sink", "msg91"). It is a
	// metric label, so it must come from a closed set.
	Name() string
	Send(ctx context.Context, m Message) (Result, error)
}

// Middleware decorates a Sender. A decorator must return the wrapped
// sender's Name, or every metric would be labelled with the decorator.
type Middleware func(Sender) Sender

// Chain wraps s with mws: Chain(s, a, b) == b(a(s)), so the first middleware
// listed is innermost, nearest the provider.
func Chain(s Sender, mws ...Middleware) Sender {
	for _, mw := range mws {
		s = mw(s)
	}
	return s
}
