package dispatch

import "github.com/zeayush/notification-system-go/internal/domain"

// The accept rules internal/fanout shares, so a broadcast and a transactional
// send are validated by one implementation.

// ValidateIdempotencyKey checks a key: required, at most MaxIdempotencyKeyLen visible ASCII.
func ValidateIdempotencyKey(k string) error { return validateIdempotencyKey(k) }

// ValidateChannels checks a channel list: nil (the template's defaults) or a non-empty list of known
// channels without repeats.
func ValidateChannels(chs []domain.Channel) error { return validateChannels(chs) }

// ValidateData checks template data: no reserved keys, at most MaxDataBytes encoded.
func ValidateData(data map[string]any) error { return validateData(data) }

// MissingVars returns the required variables of channels that data lacks.
func MissingVars(meta domain.TemplateMeta, channels []domain.Channel, data map[string]any) []string {
	return missingVars(meta, channels, data)
}

// HasSource reports which channels the template version can render.
func HasSource(meta domain.TemplateMeta) map[domain.Channel]bool { return hasSource(meta) }
