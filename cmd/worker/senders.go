package main

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/zeayush/notification-system-go/internal/channel/email"
	"github.com/zeayush/notification-system-go/internal/channel/push"
	"github.com/zeayush/notification-system-go/internal/channel/sinksender"
	"github.com/zeayush/notification-system-go/internal/channel/sms"
	"github.com/zeayush/notification-system-go/internal/config"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/tracking"
	"github.com/zeayush/notification-system-go/internal/worker"
)

// providerHTTPClient is shared by the HTTP providers. No overall Timeout: the
// processor bounds every send with SEND_TIMEOUT through its context, and a
// client timeout would cut a send short of that without the worker knowing.
func providerHTTPClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // documented to be *http.Transport
	t.MaxIdleConnsPerHost = 256                          // the senders of every pool talk to one host each
	t.IdleConnTimeout = 90 * time.Second
	return &http.Client{Transport: t}
}

// channelDeps is what one channel's processor needs that differs by channel.
type channelDeps struct {
	sender  provider.Sender
	builder worker.Builder
	meta    worker.MetaFunc
}

// senderDeps are what the provider chains share.
type senderDeps struct {
	cfg    config.Config
	hc     *http.Client
	clock  clock.Clock
	signer *tracking.Signer
	chaos  provider.ChaosSource // *queue.Queue
	log    *slog.Logger
	m      *provider.Metrics
	reg    prometheus.Registerer // the channels' own metrics
}

// chaosTTL is how long a worker caches a provider's chaos settings: an admin
// change reaches every worker within it.
const chaosTTL = time.Second

// rateBurst lets a provider's limiter absorb a short burst.
const rateBurst = 10

const sinkProvider = config.SMSSink

// buildChannels returns the sender, builder and template metadata per
// channel (PLAN §24.5), and a func that closes the senders that hold
// connections; call it after the pools have stopped.
//
// Every provider is wrapped, innermost first, in a rate limit (SMS
// providers), chaos and a circuit breaker, so chaos-injected failures open
// the breaker as real ones would. SMS fails over from SMS_PRIMARY to
// SMS_SECONDARY within one attempt.
func buildChannels(ctx context.Context, d senderDeps) (map[domain.Channel]channelDeps, func(), error) {
	cfg := d.cfg
	base := worker.BaseBuilder{Clock: d.clock}
	links, err := tracking.NewLinks(d.signer, cfg.PublicURL)
	if err != nil {
		return nil, nil, fmt.Errorf("tracking links: %w", err)
	}

	fcm, err := newFCM(ctx, cfg.FCM, d.hc)
	if err != nil {
		return nil, nil, err
	}
	smsSender, err := d.smsSender()
	if err != nil {
		return nil, nil, err
	}
	smtpPool, err := email.NewPool(cfg.SMTP, d.clock)
	if err != nil {
		return nil, nil, fmt.Errorf("email sender: %w", err)
	}
	// One Builder is both the builder and the MetaFunc, so the template's
	// unsubscribe link and the List-Unsubscribe header follow one rule.
	eb := email.NewBuilder(base, links)

	return map[domain.Channel]channelDeps{
		domain.ChannelEmail: {sender: d.wrap(smtpPool, 0), builder: eb, meta: eb.Meta},
		domain.ChannelPush:  {sender: d.wrap(fcm, 0), builder: push.NewBuilder(base, links), meta: worker.NoMeta},
		domain.ChannelSMS:   {sender: smsSender, builder: sms.NewBuilder(base, d.log, sms.NewMetrics(d.reg)), meta: worker.NoMeta},
	}, func() { _ = smtpPool.Close() }, nil
}

// wrap decorates a provider: rate limit (rps > 0), chaos, breaker.
func (d senderDeps) wrap(s provider.Sender, rps float64) provider.Sender {
	var mws []provider.Middleware
	if rps > 0 {
		mws = append(mws, provider.RateLimit(rps, rateBurst))
	}
	b := d.cfg.Breaker
	mws = append(mws,
		provider.Chaos(d.chaos, chaosTTL, d.clock, rand.Float64, d.log, d.m),
		provider.Breaker(provider.BreakerConfig{
			Window: b.Window, MinRequests: b.MinRequests, FailRatio: b.FailRatio, Consecutive: b.Consecutive, OpenFor: b.OpenFor,
		}, d.clock, d.m),
	)
	return provider.Chain(s, mws...)
}

// smsSender is SMS_PRIMARY's chain, failing over to SMS_SECONDARY's if set.
func (d senderDeps) smsSender() (provider.Sender, error) {
	primary, err := d.smsProvider(d.cfg.SMS.Primary)
	if err != nil {
		return nil, err
	}
	if d.cfg.SMS.Secondary == "" {
		return primary, nil
	}
	secondary, err := d.smsProvider(d.cfg.SMS.Secondary)
	if err != nil {
		return nil, err
	}
	return sms.NewFailover(primary, secondary, d.m), nil
}

func (d senderDeps) smsProvider(name string) (provider.Sender, error) {
	c := d.cfg.SMS
	switch name {
	case config.SMSMSG91:
		return d.wrap(sms.NewMSG91(sms.MSG91Config{BaseURL: c.MSG91.BaseURL, AuthKey: c.MSG91.AuthKey.Reveal()}, d.hc), c.MSG91.RPS), nil
	case config.SMSTwilio:
		return d.wrap(sms.NewTwilio(sms.TwilioConfig{
			BaseURL: c.Twilio.BaseURL, AccountSID: c.Twilio.AccountSID, AuthToken: c.Twilio.AuthToken.Reveal(),
			From: c.Twilio.From, CallbackBase: d.cfg.PublicURL,
		}, d.hc), c.Twilio.RPS), nil
	case config.SMSSink:
		s, err := sinksender.New(sinkProvider, d.cfg.Worker.SinkURL, d.hc)
		if err != nil {
			return nil, fmt.Errorf("sms sink sender: %w", err)
		}
		return d.wrap(s, 0), nil
	}
	return nil, fmt.Errorf("unknown SMS provider %q", name) // config validates it
}

// newFCM reads the service-account key, if any, and builds the FCM sender.
func newFCM(ctx context.Context, cfg config.FCMConfig, hc *http.Client) (*push.FCM, error) {
	var creds []byte
	if cfg.CredentialsFile != "" {
		b, err := os.ReadFile(cfg.CredentialsFile)
		if err != nil {
			return nil, fmt.Errorf("read FCM_CREDENTIALS_FILE: %w", err)
		}
		creds = b
	}
	f, err := push.NewFCM(ctx, push.Config{
		Endpoint:    cfg.Endpoint,
		ProjectID:   cfg.ProjectID,
		Credentials: creds,
		Concurrency: cfg.Concurrency,
	}, hc)
	if err != nil {
		return nil, fmt.Errorf("push sender: %w", err)
	}
	return f, nil
}
