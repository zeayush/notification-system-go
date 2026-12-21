package domain

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// User is a recipient, identified by the caller's own ID (for example a hotel guest ID).
type User struct {
	ID string
	// Name, Email and PhoneE164 are optional. Email is stored lower-cased;
	// the store normalises it, so callers don't have to.
	Name      string
	Email     string
	PhoneE164 string
	Locale    string
	Timezone  string
	// Attrs are segment attributes for broadcasts ({"city": "BLR", "tier": "gold"}).
	Attrs     map[string]string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Platform is a push device platform.
type Platform string

// Platforms.
const (
	PlatformAndroid Platform = "android"
	PlatformIOS     Platform = "ios"
	PlatformWeb     Platform = "web"
)

// ParsePlatform returns the Platform named by s, or a *ValidationError.
func ParsePlatform(s string) (Platform, error) {
	switch p := Platform(s); p {
	case PlatformAndroid, PlatformIOS, PlatformWeb:
		return p, nil
	}
	return "", &ValidationError{Field: "platform", Msg: fmt.Sprintf("unknown platform %q", truncate(s, 32))}
}

// Device is a push registration. A token belongs to at most one user: registering
// it for another user moves it.
type Device struct {
	ID       uuid.UUID
	UserID   string
	Platform Platform
	Token    string
}

// Category groups templates for preferences (security, transactional, reminders, marketing).
type Category struct {
	Name string
	// Mandatory categories (security) can't be disabled by preferences.
	Mandatory bool
}
