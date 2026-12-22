package domain

import (
	"slices"

	"github.com/google/uuid"
)

// Scope is a permission granted to an API client.
type Scope string

// Scopes.
const (
	ScopeSend  Scope = "send"
	ScopeAdmin Scope = "admin"
	// ScopeDemo is for the web push demo page, whose key is public: it can
	// only register devices, and only for users whose ID has DemoUserPrefix.
	ScopeDemo Scope = "demo"
)

// DemoUserPrefix marks the user IDs a demo-scoped key may register devices
// for. A public key that could attach a device to any user would let anyone
// receive that user's notifications.
const DemoUserPrefix = "demo_"

// Client is an API caller, authenticated by an API key.
type Client struct {
	ID       uuid.UUID
	Name     string
	Scopes   []Scope
	Disabled bool
}

// HasScope reports whether c was granted s. The admin scope implies every other scope.
func (c Client) HasScope(s Scope) bool {
	return slices.Contains(c.Scopes, s) || slices.Contains(c.Scopes, ScopeAdmin)
}
