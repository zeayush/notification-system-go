package domain

// Preferences maps category → channel → enabled.
type Preferences map[string]map[Channel]bool

// EffectivePreferences is a user's preferences with category defaults applied.
type EffectivePreferences struct {
	// Values holds every category and deliverable channel. A mandatory category
	// is always enabled.
	Values Preferences
	// Mandatory lists the categories preferences cannot change, sorted.
	Mandatory []string
}
