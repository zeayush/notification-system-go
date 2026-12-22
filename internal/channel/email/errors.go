package email

import (
	"errors"
	"net/textproto"
	"regexp"
	"strconv"

	"github.com/zeayush/notification-system-go/internal/provider"
)

// stage is the SMTP command a reply answered.
type stage uint8

const (
	stageConn stage = iota // dial, greeting, EHLO, STARTTLS, AUTH, RSET
	stageMail              // MAIL FROM
	stageRcpt              // RCPT TO
	stageData              // DATA, the message, and the final "."
)

// enhancedRe matches an RFC 3463 enhanced status code at the start of a reply
// text: class.subject.detail, e.g. "5.1.1".
var enhancedRe = regexp.MustCompile(`^([245])\.(\d{1,3})\.(\d{1,3})(?:\s|$)`)

// classify reports whether the session survives a failure at stage s (after
// an RSET), and maps the failure to a provider error (PLAN §11.2):
//
//	stage   reply                         kind             code           session
//	conn    anything                      Retryable        smtp_conn      no
//	rcpt    5xx, mailbox status (X.1.x)   InvalidAddress   smtp_5xx_rcpt  yes
//	any     other 5xx                     Permanent        smtp_5xx       yes
//	any     421                           Retryable        smtp_4xx       no (server closing)
//	any     other 4xx                     Retryable        smtp_4xx       yes
//	any     not a reply (EOF, timeout)    Retryable        smtp_conn      no
//
// Connection-stage failures are always retryable, even an AUTH 535: one bad
// credential must not fail every queued email permanently.
//
// Addresses are removed from the reply text before it becomes last_error.
func classify(s stage, err error) (reusable bool, perr error) {
	var te *textproto.Error
	if !errors.As(err, &te) {
		return false, provider.Retryable("smtp_conn", 0, err)
	}
	clean := &textproto.Error{Code: te.Code, Msg: redactAddresses(te.Msg)}
	switch {
	case s == stageConn:
		return false, provider.Retryable("smtp_conn", 0, clean)
	case te.Code >= 500 && s == stageRcpt && badMailbox(te):
		return true, provider.InvalidAddress("smtp_5xx_rcpt", clean)
	case te.Code >= 500:
		return true, provider.Permanent("smtp_5xx", clean)
	case te.Code == 421:
		return false, provider.Retryable("smtp_4xx", 0, clean)
	case te.Code >= 400:
		return true, provider.Retryable("smtp_4xx", 0, clean)
	}
	// A 1xx–3xx where a 2xx was due: the session is confused.
	return false, provider.Retryable("smtp_conn", 0, clean)
}

// badMailbox reports whether a 5xx reply to RCPT is about the address
// itself: enhanced status X.1.x (addressing: no such user, bad syntax,
// mailbox moved). Without an enhanced code, 550/551/553 are taken to mean
// that. A policy rejection (5.7.1 relay denied, spam) is not: suppressing the
// recipient for our own relay's misconfiguration would silently stop their
// email for good.
func badMailbox(te *textproto.Error) bool {
	if m := enhancedRe.FindStringSubmatch(te.Msg); m != nil {
		subject, _ := strconv.Atoi(m[2])
		return subject == 1
	}
	return te.Code == 550 || te.Code == 551 || te.Code == 553
}
