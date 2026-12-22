package worker

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/template"
)

// ProcessorDeps are a Processor's collaborators, for one channel.
type ProcessorDeps struct {
	Clock    clock.Clock
	Renderer renderer // *template.Renderer
	Builder  Builder
	// Sender is the channel's full chain (provider plus middlewares).
	Sender provider.Sender
	Policy Policy
	// Meta supplies per-delivery template metadata; nil means NoMeta.
	Meta MetaFunc
	// SendTimeout bounds rendering and the provider call, each.
	SendTimeout time.Duration
	Log         *slog.Logger
	Metrics     *Metrics
}

// Processor turns one claimed delivery into an Outcome. It is the only place
// with per-delivery decisions (PLAN §24.6).
type Processor struct{ ProcessorDeps }

// NewProcessor returns a Processor. It panics on missing dependencies: that
// is a wiring bug, found at start-up.
func NewProcessor(d ProcessorDeps) *Processor {
	if d.Clock == nil || d.Renderer == nil || d.Builder == nil || d.Sender == nil || d.Log == nil || d.Metrics == nil {
		panic("worker.NewProcessor: nil dependency")
	}
	if d.SendTimeout <= 0 {
		panic("worker.NewProcessor: SendTimeout must be positive")
	}
	if d.Meta == nil {
		d.Meta = NoMeta
	}
	return &Processor{d}
}

// Process never returns an error: every path ends in an Outcome, so the pool
// treats processing as infallible and error handling lives in Policy.
//
// The row is claimed by the time this runs, so the work is detached from
// ctx: on SIGTERM an HTTP call already on the wire finishes and its result is
// recorded, instead of becoming an ambiguous retry that may duplicate the
// message. SendTimeout bounds each step instead.
func (p *Processor) Process(ctx context.Context, d domain.ClaimedDelivery) domain.Outcome {
	ctx = context.WithoutCancel(ctx)
	now := p.Clock.Now()

	switch {
	case d.ExpiresAt != nil && now.After(*d.ExpiresAt):
		return settle(d, domain.StatusExpired, "", "", now)
	case d.User == nil: // deleted after planning
		return settle(d, domain.StatusSkipped, domain.SkipNoAddress, "", now)
	case !d.Allowed:
		return settle(d, domain.StatusSkipped, domain.SkipOptedOut, "", now)
	case d.Suppressed:
		return settle(d, domain.StatusSkipped, domain.SkipSuppressed, "", now)
	case d.Channel == domain.ChannelPush && len(d.Devices) == 0:
		return settle(d, domain.StatusSkipped, domain.SkipNoDevice, "", now)
	case d.Channel != domain.ChannelPush && d.Address == "": // scrubbed when the user was deleted (A12)
		return settle(d, domain.StatusSkipped, domain.SkipNoAddress, "", now)
	}

	r, err := p.render(ctx, d)
	if err != nil {
		var (
			dataErr   *domain.TemplateDataError
			renderErr *template.RenderError
		)
		switch {
		case errors.Is(err, template.ErrNoTemplate):
			// The source for this channel and locale (and the fallbacks) is
			// gone: not a failure of the send, so not FAILED.
			return settle(d, domain.StatusSkipped, domain.SkipNoTemplate, "", now)
		case errors.As(err, &dataErr), errors.As(err, &renderErr):
			// The same input fails the same way every time.
			return settle(d, domain.StatusFailed, "", "render: "+err.Error(), now)
		}
		// A store error while loading the template: worth retrying, and it
		// counts as an attempt so a persistent one ends in FAILED.
		return p.Policy.Decide(d, provider.Result{}, provider.Retryable("render_store", 0, err), p.Clock.Now())
	}

	msg, err := p.Builder.Build(d, r)
	if err != nil {
		return settle(d, domain.StatusFailed, "", "build: "+err.Error(), now)
	}

	sendCtx, cancel := context.WithTimeout(ctx, p.SendTimeout)
	defer cancel()
	start := time.Now() // real time: the metric measures the provider, not the test clock
	res, err := p.Sender.Send(sendCtx, msg)
	if res.Provider == "" {
		res.Provider = p.Sender.Name()
	}
	p.Metrics.observeSend(d.Channel, p.Sender.Name(), err, time.Since(start))
	if err != nil && provider.Ambiguous(err) {
		// The provider may have accepted it; the retry may duplicate it.
		p.Log.WarnContext(ctx, "ambiguous send failure; retrying may duplicate",
			slog.String(logging.KeyDeliveryID, d.ID.String()), slog.Int(logging.KeyAttempt, d.Attempts),
			slog.String(logging.KeyProvider, res.Provider), logging.Err(err))
	}
	return p.Policy.Decide(d, res, err, p.Clock.Now())
}

func (p *Processor) render(ctx context.Context, d domain.ClaimedDelivery) (template.Rendered, error) {
	ctx, cancel := context.WithTimeout(ctx, p.SendTimeout)
	defer cancel()
	ref := domain.TemplateRef{
		Template: d.TemplateKey, Version: d.TemplateVersion, Channel: d.Channel, Locale: d.User.Locale,
	}
	vars := template.Vars{
		Data: d.Data,
		User: template.UserVars{Name: d.User.Name, Locale: d.User.Locale, Timezone: d.User.Timezone},
		Meta: p.Meta(d),
	}
	return p.Renderer.Render(ctx, ref, vars)
}
