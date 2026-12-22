package receipts

import (
	"context"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Push receipt events, as the demo page's service worker posts them.
const (
	PushDelivered = "delivered" // the notification was shown
	PushOpened    = "opened"    // the user tapped it
)

// PushReceipt records what a device reported about a push: delivered (shown)
// or opened (tapped). FCM itself reports neither for web push, so the
// receiving page tells us; the caller has already checked the receipt token.
// An unknown event is a *domain.ValidationError; an unknown ID is not an
// error.
func (s *Service) PushReceipt(ctx context.Context, id uuid.UUID, event string, meta Meta) error {
	var (
		to domain.Status
		ev domain.EventType
	)
	switch event {
	case PushDelivered:
		to, ev = domain.StatusDelivered, domain.EventDelivered
	case PushOpened:
		to, ev = domain.StatusOpened, domain.EventOpened
	default:
		return &domain.ValidationError{Field: "event", Msg: `must be "delivered" or "opened"`}
	}
	return s.advance(ctx, id, to, s.event(ev, meta))
}
