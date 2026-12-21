package domain

// SkipReason says why a delivery was SKIPPED. Stored in deliveries.skip_reason.
type SkipReason string

// Skip reasons.
const (
	SkipOptedOut           SkipReason = "opted_out"
	SkipNoAddress          SkipReason = "no_address"
	SkipNoDevice           SkipReason = "no_device"
	SkipSuppressed         SkipReason = "suppressed"
	SkipUnsupportedChannel SkipReason = "unsupported_channel"
	SkipNoTemplate         SkipReason = "no_template"
	SkipInvalidAddress     SkipReason = "invalid_address"
	SkipFrequencyCap       SkipReason = "frequency_cap"
)
