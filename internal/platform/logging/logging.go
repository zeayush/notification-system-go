// Package logging builds the process logger and owns the attribute keys and the
// PII masking every package uses. The logger is injected; nothing here is global.
package logging

import (
	"io"
	"log/slog"
)

// Attribute keys. Use these constants, never string literals, so dashboards and
// grep don't drift.
const (
	KeyNotificationID = "notification_id"
	KeyDeliveryID     = "delivery_id"
	KeyChannel        = "channel"
	KeyProvider       = "provider"
	KeyAttempt        = "attempt"
	KeyStream         = "stream"
	KeyRequestID      = "request_id"
	KeyClient         = "client"
	KeyError          = "err"
)

// Formats accepted by New.
const (
	FormatJSON = "json"
	FormatText = "text"
)

// New returns a logger writing to w in the given format ("json" for compose,
// "text" for a terminal). An unknown format falls back to JSON; config
// validation rejects it before New is called.
func New(w io.Writer, format string, level slog.Level) *slog.Logger {
	opts := &slog.HandlerOptions{Level: level}
	if format == FormatText {
		return slog.New(slog.NewTextHandler(w, opts))
	}
	return slog.New(slog.NewJSONHandler(w, opts))
}

// Err returns the attribute for an error under KeyError.
func Err(err error) slog.Attr {
	if err == nil {
		return slog.String(KeyError, "")
	}
	return slog.String(KeyError, err.Error())
}
