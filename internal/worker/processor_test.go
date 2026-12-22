package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/provider/providertest"
	"github.com/zeayush/notification-system-go/internal/template"
)

// failingBuilder fails every Build.
type failingBuilder struct{}

func (failingBuilder) Build(domain.ClaimedDelivery, template.Rendered) (provider.Message, error) {
	return provider.Message{}, errors.New("no subject")
}

func sendable(ch domain.Channel) domain.ClaimedDelivery {
	d := claimedOn(ch, 1, 5)
	d.TemplateKey, d.TemplateVersion = "booking_confirmed", 3
	d.User = &domain.User{ID: "u1", Name: "Asha", Locale: "hi-IN", Timezone: "Asia/Kolkata"}
	d.Allowed = true
	if ch == domain.ChannelPush {
		d.Address = ""
		d.Devices = []domain.Device{{ID: uuid.Must(uuid.NewV7()), Token: "tok"}}
	}
	return d
}

func TestProcess(t *testing.T) {
	t.Parallel()
	past := t0.Add(-time.Minute)
	tests := []struct {
		name     string
		mutate   func(*domain.ClaimedDelivery)
		render   error
		builder  Builder
		steps    []providertest.Step
		next     domain.Status
		reason   domain.SkipReason
		sends    int
		lastErrP string // prefix
	}{
		{name: "expired", mutate: func(d *domain.ClaimedDelivery) { d.ExpiresAt = &past }, next: domain.StatusExpired},
		{name: "user deleted", mutate: func(d *domain.ClaimedDelivery) { d.User = nil }, next: domain.StatusSkipped, reason: domain.SkipNoAddress},
		{name: "opted out", mutate: func(d *domain.ClaimedDelivery) { d.Allowed = false }, next: domain.StatusSkipped, reason: domain.SkipOptedOut},
		{name: "suppressed", mutate: func(d *domain.ClaimedDelivery) { d.Suppressed = true }, next: domain.StatusSkipped, reason: domain.SkipSuppressed},
		{name: "address scrubbed", mutate: func(d *domain.ClaimedDelivery) { d.Address = "" }, next: domain.StatusSkipped, reason: domain.SkipNoAddress},
		{name: "no template", render: template.ErrNoTemplate, next: domain.StatusSkipped, reason: domain.SkipNoTemplate},
		{
			name: "render error is permanent", render: &template.RenderError{Field: "subject", Err: errors.New("bad")},
			next: domain.StatusFailed, lastErrP: "render: ",
		},
		{name: "template store down is retried", render: errors.New("conn refused"), next: domain.StatusRetry, lastErrP: "render_store"},
		{name: "build error", builder: failingBuilder{}, next: domain.StatusFailed, lastErrP: "build: "},
		{name: "sent", next: domain.StatusSent, sends: 1},
		{
			name: "retryable", steps: []providertest.Step{{Err: provider.Retryable("http_503", 0, nil)}},
			next: domain.StatusRetry, sends: 1, lastErrP: "http_503",
		},
		{
			name: "permanent", steps: []providertest.Step{{Err: provider.Permanent("http_400", nil)}},
			next: domain.StatusFailed, sends: 1, lastErrP: "http_400",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := sendable(domain.ChannelEmail)
			if tt.mutate != nil {
				tt.mutate(&d)
			}
			sender := providertest.New("sink", tt.steps...)
			b := tt.builder
			if b == nil {
				b = BaseBuilder{}
			}
			p := NewProcessor(ProcessorDeps{
				Clock: clock.NewManual(t0), Renderer: &fakeRenderer{out: template.Rendered{Subject: "Hi"}, err: tt.render},
				Builder: b, Sender: sender, Policy: Policy{Base: time.Second, Cap: time.Minute},
				SendTimeout: time.Second, Log: discard(), Metrics: newMetrics(),
			})
			o := p.Process(t.Context(), d)
			if o.Next != tt.next || o.SkipReason != tt.reason {
				t.Fatalf("outcome = %s/%s; want %s/%s (last_error %q)", o.Next, o.SkipReason, tt.next, tt.reason, o.LastError)
			}
			if n := len(sender.Calls()); n != tt.sends {
				t.Errorf("%d sends; want %d", n, tt.sends)
			}
			if tt.lastErrP != "" && (len(o.LastError) < len(tt.lastErrP) || o.LastError[:len(tt.lastErrP)] != tt.lastErrP) {
				t.Errorf("last_error = %q; want prefix %q", o.LastError, tt.lastErrP)
			}
			if o.Attempt != d.Attempts || o.StreamID != d.StreamID || len(o.Events) == 0 {
				t.Errorf("outcome %+v lacks its fencing token, stream ID or events", o)
			}
		})
	}
}

func TestProcess_PushWithoutDevicesIsSkipped(t *testing.T) {
	t.Parallel()
	d := sendable(domain.ChannelPush)
	d.Devices = nil
	sender := providertest.New("sink")
	p := NewProcessor(ProcessorDeps{
		Clock: clock.NewManual(t0), Renderer: &fakeRenderer{}, Builder: BaseBuilder{}, Sender: sender,
		SendTimeout: time.Second, Log: discard(), Metrics: newMetrics(),
	})
	if o := p.Process(t.Context(), d); o.Next != domain.StatusSkipped || o.SkipReason != domain.SkipNoDevice {
		t.Fatalf("outcome = %s/%s", o.Next, o.SkipReason)
	}
}

func TestProcess_RendersInTheUsersLocaleAndPinnedVersion(t *testing.T) {
	t.Parallel()
	r := &fakeRenderer{}
	p := NewProcessor(ProcessorDeps{
		Clock: clock.NewManual(t0), Renderer: r, Builder: BaseBuilder{}, Sender: providertest.New("sink"),
		SendTimeout: time.Second, Log: discard(), Metrics: newMetrics(),
	})
	p.Process(t.Context(), sendable(domain.ChannelSMS))
	want := domain.TemplateRef{Template: "booking_confirmed", Version: 3, Channel: domain.ChannelSMS, Locale: "hi-IN"}
	if len(r.got) != 1 || r.got[0] != want {
		t.Fatalf("rendered %v; want %v", r.got, want)
	}
}

// A shutdown that starts after the claim must not abort the send: the row
// is ours, and an aborted HTTP call would become an ambiguous retry.
func TestProcess_CancelledContextStillSends(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	sender := providertest.New("sink", providertest.Step{Delay: 10 * time.Millisecond})
	p := NewProcessor(ProcessorDeps{
		Clock: clock.NewManual(t0), Renderer: &fakeRenderer{}, Builder: BaseBuilder{}, Sender: sender,
		SendTimeout: time.Second, Log: discard(), Metrics: newMetrics(),
	})
	if o := p.Process(ctx, sendable(domain.ChannelEmail)); o.Next != domain.StatusSent {
		t.Fatalf("outcome = %s (%s); want SENT", o.Next, o.LastError)
	}
}

func TestBaseBuilder(t *testing.T) {
	t.Parallel()
	exp := t0.Add(5 * time.Minute)
	b := BaseBuilder{Clock: clock.NewManual(t0)}
	r := template.Rendered{Subject: "S", Text: "T", HTML: "<p>H</p>", Title: "Ti", Body: "B", Link: "https://x"}

	push := sendable(domain.ChannelPush)
	push.ExpiresAt = &exp
	m, err := b.Build(push, r)
	if err != nil || m.Push == nil || m.Push.Title != "Ti" || m.Push.TTL != 5*time.Minute || m.Push.Data["delivery_id"] != push.ID.String() {
		t.Fatalf("push = %+v, %v", m.Push, err)
	}
	m, err = b.Build(sendable(domain.ChannelEmail), r)
	if err != nil || m.Email == nil || m.Email.To != "asha@example.com" || m.Email.HTML != "<p>H</p>" || m.Push != nil {
		t.Fatalf("email = %+v, %v", m.Email, err)
	}
	if _, err := b.Build(claimedOn(domain.ChannelWhatsApp, 1, 1), r); err == nil {
		t.Fatal("whatsapp built")
	}
}
