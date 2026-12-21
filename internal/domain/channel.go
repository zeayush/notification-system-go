// Package domain holds the types every other package speaks: channels, statuses,
// users, notifications, deliveries and the errors that cross the service boundary.
//
// It does no I/O, takes no context and carries no struct tags. It imports only the
// standard library and github.com/google/uuid (enforced by depguard).
package domain

import "fmt"

// Channel is a delivery medium.
type Channel string

// Channels the API accepts.
const (
	ChannelPush  Channel = "push"
	ChannelEmail Channel = "email"
	ChannelSMS   Channel = "sms"
	// ChannelWhatsApp is accepted for compatibility with the hotel's kinds table and
	// is always SKIPPED with SkipUnsupportedChannel (PLAN §0).
	ChannelWhatsApp Channel = "whatsapp"
)

// ParseChannel returns the Channel named by s, or a *ValidationError.
func ParseChannel(s string) (Channel, error) {
	switch c := Channel(s); c {
	case ChannelPush, ChannelEmail, ChannelSMS, ChannelWhatsApp:
		return c, nil
	}
	return "", &ValidationError{Field: "channel", Msg: fmt.Sprintf("unknown channel %q", truncate(s, 32))}
}

// Deliverable reports whether the system can send on c.
func (c Channel) Deliverable() bool {
	switch c {
	case ChannelPush, ChannelEmail, ChannelSMS:
		return true
	case ChannelWhatsApp:
		return false
	}
	return false
}

// DeliverableChannels returns the channels the system can send on. It returns a
// fresh slice on every call, so a caller that appends to it can't affect others.
func DeliverableChannels() []Channel {
	return []Channel{ChannelPush, ChannelEmail, ChannelSMS}
}

// Priority selects the stream (and therefore the worker pool) a delivery goes
// through. High-priority traffic is never queued behind a broadcast.
type Priority string

// Priorities.
const (
	PriorityHigh Priority = "high"
	PriorityBulk Priority = "bulk"
)

// ParsePriority returns the Priority named by s. The empty string means PriorityHigh.
func ParsePriority(s string) (Priority, error) {
	switch p := Priority(s); p {
	case "":
		return PriorityHigh, nil
	case PriorityHigh, PriorityBulk:
		return p, nil
	}
	return "", &ValidationError{Field: "priority", Msg: fmt.Sprintf("unknown priority %q", truncate(s, 32))}
}

// truncate bounds caller-supplied text that is echoed back in error messages.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
