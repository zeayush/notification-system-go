package provider

import (
	"context"

	"golang.org/x/time/rate"
)

// RateLimit keeps a provider's sends under rps per second, with burst, in
// this process (PLAN §24.5). The configured rate is each replica's share of
// the provider's limit (MSG91_RPS, TWILIO_RPS): N replicas send at N×rps.
//
// A send waits for a token. If the context's deadline comes before the next
// token, it fails at once as retryable, without waiting and without calling
// the provider.
func RateLimit(rps float64, burst int) Middleware {
	return func(next Sender) Sender {
		return &rateLimited{next: next, lim: rate.NewLimiter(rate.Limit(rps), max(1, burst))}
	}
}

type rateLimited struct {
	next Sender
	lim  *rate.Limiter
}

func (r *rateLimited) Name() string { return r.next.Name() }

func (r *rateLimited) Send(ctx context.Context, m Message) (Result, error) {
	if err := r.lim.Wait(ctx); err != nil {
		return Result{Provider: r.next.Name()}, Retryable("local_rate_limit", 0, err)
	}
	return r.next.Send(ctx, m)
}
