package logging

import (
	"log/slog"
	"regexp"
	"strings"
)

// Email returns an "email" attribute with the local part masked: a***@example.com.
// Addresses are never logged raw.
func Email(addr string) slog.Attr {
	return slog.String("email", MaskEmail(addr))
}

// Phone returns a "phone" attribute with the middle digits masked: +9198******78.
func Phone(e164 string) slog.Attr {
	return slog.String("phone", MaskPhone(e164))
}

// MaskEmail keeps the first character of the local part and the whole domain.
// Input without an "@" is fully masked.
func MaskEmail(addr string) string {
	if addr == "" {
		return ""
	}
	at := strings.LastIndexByte(addr, '@')
	if at <= 0 {
		return "***"
	}
	return addr[:1] + "***" + addr[at:]
}

// MaskPhone keeps the first five and the last two characters
// (country code and a couple of digits for support), masking the rest.
func MaskPhone(s string) string {
	const keepHead, keepTail = 5, 2
	if s == "" {
		return ""
	}
	if len(s) < keepHead+keepTail+1 {
		return "***"
	}
	return s[:keepHead] + strings.Repeat("*", len(s)-keepHead-keepTail) + s[len(s)-keepTail:]
}

var (
	emailRe = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	// Seven or more digits in a row: a phone number or anything else worth hiding.
	digitsRe = regexp.MustCompile(`\d{7,}`)
)

// Scrub masks anything in s that looks like an email address or a phone number.
// It is a safety net for text we don't control (provider error messages such as
// "550 <a@b.com> unknown user") before it is stored or logged, not a licence to
// log addresses.
func Scrub(s string) string {
	// Matches don't overlap, so in "a@b.com@c.com" one pass masks the first
	// address and leaves "b.com@c.com". Each pass puts a "*" before at least
	// one "@", which then can't match again, so this ends.
	for emailRe.MatchString(s) {
		s = emailRe.ReplaceAllStringFunc(s, MaskEmail)
	}
	return digitsRe.ReplaceAllStringFunc(s, func(d string) string {
		return strings.Repeat("*", len(d)-2) + d[len(d)-2:]
	})
}
