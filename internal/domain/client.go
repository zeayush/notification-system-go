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
)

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
