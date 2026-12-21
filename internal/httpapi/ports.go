// Package httpapi is the HTTP layer: routes, middleware, DTOs and the mapping
// from domain errors to responses. Handlers are thin; logic lives in services
// and the store, which reach this package only through the interfaces below.
package httpapi

import (
	"context"

	"github.com/zeayush/notification-system-go/internal/domain"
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

// PingFunc checks a dependency for /readyz.
type PingFunc func(ctx context.Context) error
