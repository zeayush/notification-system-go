// Package httpapi is the HTTP layer: routes, middleware, DTOs and the mapping
// from domain errors to responses. Handlers are thin; logic lives in services
// and the store, which reach this package only through the interfaces below.
package httpapi

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/dispatch"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/fanout"
	"github.com/zeayush/notification-system-go/internal/provider"
	"github.com/zeayush/notification-system-go/internal/receipts"
	"github.com/zeayush/notification-system-go/internal/template"
)

// AuthStore finds the API client that owns a key.
type AuthStore interface {
	// ClientByKeyHash returns domain.ErrNotFound for an unknown hash.
	ClientByKeyHash(ctx context.Context, keyHash [32]byte) (domain.Client, error)
}

// UserStore manages users, their devices and their preferences.
type UserStore interface {
	UpsertUser(ctx context.Context, u domain.User) (domain.User, error)
	GetUser(ctx context.Context, id string) (domain.User, error)
	DeleteUser(ctx context.Context, id string) error
	RegisterDevice(ctx context.Context, d domain.Device) (domain.Device, error)
	RemoveDevice(ctx context.Context, userID, token string) error
	GetPreferences(ctx context.Context, userID string) (domain.EffectivePreferences, error)
	SetPreferences(ctx context.Context, userID string, p domain.Preferences) error
}

// TemplateAdmin manages templates (*template.Admin). Errors follow the domain
// contract: *domain.ValidationError, domain.ErrConflict, domain.ErrNotFound,
// domain.ErrTemplateNotFound.
type TemplateAdmin interface {
	CreateTemplate(ctx context.Context, key, category string, defaults []domain.Channel) error
	CreateVersion(ctx context.Context, key string, srcs []domain.TemplateSource) (int, []template.Warning, error)
	Publish(ctx context.Context, key string, version int) error
	Template(ctx context.Context, key string) (domain.TemplateInfo, error)
	Preview(ctx context.Context, key string, version int, v template.Vars) ([]template.Preview, error)
}

// Dispatcher accepts transactional sends (*dispatch.Service). Errors follow
// the domain contract; see dispatch.Service.Send.
type Dispatcher interface {
	Send(ctx context.Context, clientID uuid.UUID, cmd dispatch.SendCommand) (dispatch.Result, error)
}

// Broadcaster accepts and tracks broadcasts (*fanout.Service). Errors follow
// the domain contract; Cancel returns domain.ErrConflict once the broadcast
// is COMPLETED or CANCELLED.
type Broadcaster interface {
	Create(ctx context.Context, clientID uuid.UUID, cmd fanout.BroadcastCommand) (dispatch.Result, error)
	Progress(ctx context.Context, id uuid.UUID, clientID *uuid.UUID) (domain.BroadcastProgress, error)
	Cancel(ctx context.Context, id uuid.UUID) (domain.NotificationStatus, error)
}

// NotificationStore reads notifications and delivery history. A nil clientID
// means an admin caller; otherwise another client's rows are not found (A13).
type NotificationStore interface {
	GetNotification(ctx context.Context, id uuid.UUID, clientID *uuid.UUID) (domain.Notification, error)
	NotificationTimeline(ctx context.Context, notificationID uuid.UUID) ([]domain.DeliveryView, error)
	UserDeliveries(ctx context.Context, userID string, clientID *uuid.UUID,
		before *domain.DeliveryCursor, limit int) ([]domain.Delivery, error)
}

// Receipts records opens, clicks, unsubscribes and push receipts
// (*receipts.Service). An unknown delivery is not an error; a mandatory
// category's unsubscribe and an unknown push event are a
// *domain.ValidationError.
type Receipts interface {
	Opened(ctx context.Context, id uuid.UUID, meta receipts.Meta) error
	Clicked(ctx context.Context, id uuid.UUID, target string, meta receipts.Meta) error
	Unsubscribed(ctx context.Context, id uuid.UUID, meta receipts.Meta) error
	PushReceipt(ctx context.Context, id uuid.UUID, event string, meta receipts.Meta) error
}

// ProviderReceipts applies SMS delivery reports (*receipts.Service). An error
// means the store failed: the webhook answers 503 so the provider retries.
type ProviderReceipts interface {
	ProviderReceipts(ctx context.Context, provider string, rs []receipts.ProviderReceipt) error
	TwilioStatus(ctx context.Context, id uuid.UUID, status, errorCode string) error
}

// ChaosAdmin reads and sets provider chaos (*queue.Queue).
type ChaosAdmin interface {
	SetChaos(ctx context.Context, provider string, s provider.ChaosSettings) error
	AllChaos(ctx context.Context, providers []string) (map[string]provider.ChaosSettings, error)
}

// DeadLetters lists FAILED deliveries (*postgres.Store), newest first; the
// cursor's CreatedAt holds the row's updated_at.
type DeadLetters interface {
	DeadLetters(ctx context.Context, channel domain.Channel, since *time.Time,
		before *domain.DeliveryCursor, limit int) ([]domain.DeliveryView, error)
}

// Redriver retries one dead letter (*dispatch.Redriver). Errors:
// domain.ErrNotFound, domain.ErrConflict (not FAILED).
type Redriver interface {
	Redrive(ctx context.Context, id uuid.UUID) error
}

// PingFunc checks a dependency for /readyz.
type PingFunc func(ctx context.Context) error
