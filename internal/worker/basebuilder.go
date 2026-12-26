package worker

import (
	"fmt"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/template"
)

// minPushTTL keeps a push that is about to expire deliverable at all: a TTL
// of 0 means "the provider's default" (weeks), the opposite of what's meant.
const minPushTTL = time.Second

// BaseBuilder is the channel-agnostic mapping from a claimed delivery and its
// rendered content to a provider message. The channels' own builders call it
// first and then add tracking (pixel, links, List-Unsubscribe).
type BaseBuilder struct {
	Clock clock.Clock // for the push TTL
}

// Build implements Builder.
func (b BaseBuilder) Build(d domain.ClaimedDelivery, r template.Rendered) (provider.Message, error) {
	m := provider.Message{
		DeliveryID: d.ID.String(), Channel: d.Channel, Priority: d.Priority, ExpiresAt: d.ExpiresAt,
	}
	switch d.Channel {
	case domain.ChannelEmail:
		m.Email = &provider.EmailContent{To: d.Address, Subject: r.Subject, Text: r.Text, HTML: r.HTML}
	case domain.ChannelPush:
		m.Push = &provider.PushContent{
			Devices: d.Devices, Title: r.Title, Body: r.Body, Link: r.Link,
			// The app reports opens against the delivery ID.
			Data: map[string]string{"delivery_id": d.ID.String()},
		}
		if d.ExpiresAt != nil && b.Clock != nil {
			m.Push.TTL = max(d.ExpiresAt.Sub(b.Clock.Now()), minPushTTL)
		}
	case domain.ChannelSMS:
		m.SMS = &provider.SMSContent{To: d.Address, Body: r.Body, ProviderParams: r.ProviderParams}
	case domain.ChannelWhatsApp:
		// Planned as SKIPPED and never claimed; reaching here is a bug.
		return provider.Message{}, fmt.Errorf("channel %s is not deliverable", d.Channel)
	default:
		return provider.Message{}, fmt.Errorf("unknown channel %q", d.Channel)
	}
	return m, nil
}
