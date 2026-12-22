// Package prefs decides, per channel, whether a recipient gets a delivery or a
// SKIPPED row and why (PLAN §13).
//
// It is one pure function, used by the send path and by fan-out. Its inputs are
// loaded in one query (domain.RecipientState), so fan-out can run it a million
// times in Go without a million queries, and the whole preference model is
// unit-tested in milliseconds.
package prefs

import "github.com/zeayush/notification-system-go/internal/domain"

// Input is one recipient and one notification.
type Input struct {
	// Channels are the requested channels, or the template's defaults. They may
	// include whatsapp and may repeat.
	Channels []domain.Channel
	Category domain.Category
	// HasSource says which channels the pinned template version can render.
	HasSource map[domain.Channel]bool
	State     domain.RecipientState
}

// Decision is the outcome for one channel.
type Decision struct {
	Channel domain.Channel
	Status  domain.Status     // PENDING or SKIPPED
	Reason  domain.SkipReason // set when SKIPPED
	Address string            // email or E.164 snapshot when PENDING; "" for push
}

// Resolve returns one decision per distinct channel, in the order first given.
// For each channel the first matching rule wins:
//
//  1. not deliverable (whatsapp)      → SKIPPED unsupported_channel
//  2. no template source              → SKIPPED no_template
//  3. no usable address or device     → SKIPPED no_address | invalid_address | no_device
//  4. the address is suppressed       → SKIPPED suppressed
//  5. opted out, category not mandatory → SKIPPED opted_out
//  6. otherwise                       → PENDING with the address snapshot
func Resolve(in Input) []Decision {
	out := make([]Decision, 0, len(in.Channels))
	seen := make(map[domain.Channel]bool, len(in.Channels))
	for _, ch := range in.Channels {
		if seen[ch] {
			continue
		}
		seen[ch] = true
		out = append(out, decide(ch, in))
	}
	return out
}

func decide(ch domain.Channel, in Input) Decision {
	skip := func(r domain.SkipReason) Decision {
		return Decision{Channel: ch, Status: domain.StatusSkipped, Reason: r}
	}
	if !ch.Deliverable() {
		return skip(domain.SkipUnsupportedChannel)
	}
	if !in.HasSource[ch] {
		return skip(domain.SkipNoTemplate)
	}

	s := in.State
	var address string
	switch ch {
	case domain.ChannelEmail:
		if s.Email == "" {
			return skip(domain.SkipNoAddress)
		}
		address = s.Email
	case domain.ChannelSMS:
		// A phone the request carried but that didn't parse wins over a stored
		// one: the caller meant that number, and should hear it was bad.
		if s.PhoneInvalid {
			return skip(domain.SkipInvalidAddress)
		}
		if s.Phone == "" {
			return skip(domain.SkipNoAddress)
		}
		address = s.Phone
	case domain.ChannelPush:
		if s.ActiveDevices == 0 {
			return skip(domain.SkipNoDevice)
		}
	case domain.ChannelWhatsApp: // handled above: not deliverable
		return skip(domain.SkipUnsupportedChannel)
	}

	// A mandatory category overrides preferences, not suppressions. A
	// preference is the user's choice; a suppression is a fact about the
	// address (it hard-bounced, or was legally unsubscribed). An OTP to a dead
	// address is still pointless, so this check comes first. Don't reorder it.
	if s.Suppressed[ch] {
		return skip(domain.SkipSuppressed)
	}
	// A channel missing from Enabled has no default row: disabled. The
	// reference data defines every (category, channel) pair, and a test in
	// store/postgres asserts it.
	if !in.Category.Mandatory && !s.Enabled[ch] {
		return skip(domain.SkipOptedOut)
	}
	return Decision{Channel: ch, Status: domain.StatusPending, Address: address}
}
