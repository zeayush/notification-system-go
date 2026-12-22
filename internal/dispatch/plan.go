package dispatch

import (
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/prefs"
	"github.com/zeayush/notification-system-go/internal/queue"
)

// planned is what one accepted notification turns into.
type planned struct {
	deliveries []domain.Delivery   // one per decision, in decision order
	now        []queue.Item        // XADD after commit
	later      []queue.DelayedItem // ZADD q:delayed after commit
}

func (p planned) nowIDs() []uuid.UUID {
	out := make([]uuid.UUID, len(p.now))
	for i, it := range p.now {
		out[i] = it.DeliveryID
	}
	return out
}

func (p planned) laterIDs() []uuid.UUID {
	out := make([]uuid.UUID, len(p.later))
	for i, it := range p.later {
		out[i] = it.DeliveryID
	}
	return out
}

// plan turns decisions into delivery rows and queue items. It is pure.
//
// A2: NextAttemptAt is the not-before time for every queued state, set on every
// row whoever enqueues it. A delayed item that the sweeper re-adds early, or a
// stream entry that arrives before send_at, still can't be claimed too soon.
//
//   - SKIPPED: no queue entry. NextAttemptAt = now (the column is NOT NULL).
//   - PENDING, due now (no send_at, or one in the past): a stream entry.
//   - PENDING, due within the horizon: a q:delayed entry due at send_at.
//   - due beyond the horizon: SCHEDULED, no queue entry. The sweeper's rule R3
//     promotes it once it comes within the horizon, so q:delayed only ever
//     holds the next hour, not a month of reminders.
func plan(n *domain.Notification, userID string, ds []prefs.Decision, now time.Time,
	horizon time.Duration, maxAttempts map[domain.Channel]int, gen ids.Gen,
) planned {
	notBefore := now
	if n.SendAt != nil && n.SendAt.After(now) {
		notBefore = *n.SendAt
	}

	p := planned{deliveries: make([]domain.Delivery, 0, len(ds))}
	for _, dec := range ds {
		d := domain.Delivery{
			ID:             gen.New(),
			NotificationID: n.ID,
			UserID:         userID,
			Channel:        dec.Channel,
			Priority:       n.Priority,
			Status:         dec.Status,
			SkipReason:     dec.Reason,
			Address:        dec.Address,
			// CHECK (max_attempts > 0) holds even for whatsapp, which has no
			// configured limit and is always skipped.
			MaxAttempts:   max(1, maxAttempts[dec.Channel]),
			NextAttemptAt: now,
		}
		if dec.Status == domain.StatusPending {
			d.NextAttemptAt = notBefore
			item := queue.Item{Stream: queue.StreamFor(d.Channel, d.Priority), DeliveryID: d.ID}
			switch {
			case notBefore.After(now.Add(horizon)):
				d.Status = domain.StatusScheduled
			case notBefore.After(now):
				p.later = append(p.later, queue.DelayedItem{Item: item, Due: notBefore})
			default:
				p.now = append(p.now, item)
			}
		}
		p.deliveries = append(p.deliveries, d)
	}
	return p
}
