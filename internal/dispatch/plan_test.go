package dispatch

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/prefs"
	"github.com/zeayush/notification-system-go/internal/queue"
)

func TestPlan(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 24, 10, 0, 0, 0, time.UTC)
	const horizon = time.Hour
	maxAttempts := map[domain.Channel]int{domain.ChannelEmail: 8, domain.ChannelSMS: 4, domain.ChannelPush: 5}
	decisions := []prefs.Decision{
		{Channel: domain.ChannelEmail, Status: domain.StatusPending, Address: "asha@example.com"},
		{Channel: domain.ChannelWhatsApp, Status: domain.StatusSkipped, Reason: domain.SkipUnsupportedChannel},
		{Channel: domain.ChannelSMS, Status: domain.StatusPending, Address: "+919812345678"},
	}

	tests := []struct {
		name       string
		sendAt     *time.Time
		wantStatus domain.Status // of the pending decisions
		wantNotBef time.Time
		now, later int
	}{
		{"send now", nil, domain.StatusPending, now, 2, 0},
		{"send_at in the past is now", ptr(now.Add(-time.Hour)), domain.StatusPending, now, 2, 0},
		{"send_at in 10 min is delayed", ptr(now.Add(10 * time.Minute)), domain.StatusPending, now.Add(10 * time.Minute), 0, 2},
		{"send_at exactly at the horizon is delayed", ptr(now.Add(horizon)), domain.StatusPending, now.Add(horizon), 0, 2},
		{"send_at in 2 h is scheduled", ptr(now.Add(2 * time.Hour)), domain.StatusScheduled, now.Add(2 * time.Hour), 0, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := &domain.Notification{ID: uuid.Must(uuid.NewV7()), Priority: domain.PriorityHigh, SendAt: tc.sendAt}
			p := plan(n, "guest_42", decisions, now, horizon, maxAttempts, &ids.Seq{})

			if len(p.deliveries) != 3 || len(p.now) != tc.now || len(p.later) != tc.later {
				t.Fatalf("deliveries %d, now %d, later %d; want 3, %d, %d",
					len(p.deliveries), len(p.now), len(p.later), tc.now, tc.later)
			}
			email, wa, sms := p.deliveries[0], p.deliveries[1], p.deliveries[2]
			for _, d := range []domain.Delivery{email, sms} {
				if d.Status != tc.wantStatus || !d.NextAttemptAt.Equal(tc.wantNotBef) {
					t.Errorf("%s: %s at %v; want %s at %v (A2)", d.Channel, d.Status, d.NextAttemptAt, tc.wantStatus, tc.wantNotBef)
				}
			}
			if wa.Status != domain.StatusSkipped || wa.SkipReason != domain.SkipUnsupportedChannel ||
				!wa.NextAttemptAt.Equal(now) || wa.MaxAttempts != 1 {
				t.Errorf("whatsapp = %+v", wa)
			}
			if email.MaxAttempts != 8 || sms.MaxAttempts != 4 || email.Address != "asha@example.com" ||
				email.UserID != "guest_42" || email.NotificationID != n.ID || email.Priority != domain.PriorityHigh {
				t.Errorf("email = %+v; sms = %+v", email, sms)
			}
			for _, it := range p.now {
				if it.Stream != queue.StreamFor(domain.ChannelEmail, domain.PriorityHigh) &&
					it.Stream != queue.StreamFor(domain.ChannelSMS, domain.PriorityHigh) {
					t.Errorf("stream %s", it.Stream)
				}
			}
			for _, it := range p.later {
				if !it.Due.Equal(tc.wantNotBef) {
					t.Errorf("due %v; want %v", it.Due, tc.wantNotBef)
				}
			}
			if got := len(p.nowIDs()) + len(p.laterIDs()); got != tc.now+tc.later {
				t.Errorf("%d enqueued IDs", got)
			}
		})
	}
}

func TestPlanAllSkipped(t *testing.T) {
	t.Parallel()
	n := &domain.Notification{ID: uuid.Must(uuid.NewV7()), Priority: domain.PriorityBulk}
	p := plan(n, "u", []prefs.Decision{
		{Channel: domain.ChannelPush, Status: domain.StatusSkipped, Reason: domain.SkipNoDevice},
	}, time.Now(), time.Hour, nil, &ids.Seq{})
	if len(p.deliveries) != 1 || len(p.now) != 0 || len(p.later) != 0 {
		t.Fatalf("%+v", p)
	}
	if d := p.deliveries[0]; d.NextAttemptAt.IsZero() || d.MaxAttempts != 1 || d.Priority != domain.PriorityBulk {
		t.Errorf("delivery = %+v", d)
	}
}

func TestPlanUsesThePriorityStream(t *testing.T) {
	t.Parallel()
	n := &domain.Notification{ID: uuid.Must(uuid.NewV7()), Priority: domain.PriorityBulk}
	p := plan(n, "u", []prefs.Decision{{Channel: domain.ChannelPush, Status: domain.StatusPending}},
		time.Now(), time.Hour, map[domain.Channel]int{domain.ChannelPush: 5}, &ids.Seq{})
	if len(p.now) != 1 || p.now[0].Stream != "q:push:bulk" || p.now[0].DeliveryID != p.deliveries[0].ID {
		t.Fatalf("now = %+v", p.now)
	}
}
