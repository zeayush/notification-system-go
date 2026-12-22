package sms

import (
	"context"
	"errors"

	"github.com/zeayush/notification-system-go/internal/provider"
)

// Failover sends through primary and, if it fails retryably (including an
// open breaker) or can't send this message at all, through secondary within
// the same attempt (PLAN §11.3, §24.5).
//
// A timeout on the primary fails over too, though the primary may have
// accepted the message before the connection died: the user can get the SMS
// twice, once from each provider. For an OTP, late is worse than twice.
//
// A permanent or invalid-address error from the primary is final: the number
// or the message is bad, and the secondary would say the same.
type Failover struct {
	primary, secondary provider.Sender
	m                  *provider.Metrics
}

// NewFailover returns a Failover.
func NewFailover(primary, secondary provider.Sender, m *provider.Metrics) *Failover {
	return &Failover{primary: primary, secondary: secondary, m: m}
}

// Name implements provider.Sender. The provider that actually sent a message
// is in Result.Provider.
func (f *Failover) Name() string { return "sms" }

// Send implements provider.Sender.
func (f *Failover) Send(ctx context.Context, m provider.Message) (provider.Result, error) {
	res, err := f.primary.Send(ctx, m)
	if err == nil || ctx.Err() != nil {
		return res, err
	}
	unsupported := errors.Is(err, provider.ErrUnsupported)
	if k, _ := provider.Classify(err); k != provider.KindRetryable && !unsupported {
		return res, err
	}

	f.m.Failover(f.primary.Name(), f.secondary.Name())
	res2, err2 := f.secondary.Send(ctx, m)
	if err2 == nil {
		res2.FailoverFrom = f.primary.Name()
		return res2, nil
	}
	if unsupported {
		// The primary never judged the message; only the secondary's
		// verdict counts.
		return res2, err2
	}
	// Both failed. Classify takes the first *Error in the tree, the
	// primary's retryable one: try again later.
	return res2, errors.Join(err, err2)
}
