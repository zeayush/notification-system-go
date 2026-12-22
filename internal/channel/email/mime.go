// Package email sends email over SMTP through a pool of persistent
// connections (PLAN §11.2), and builds tracked messages: click-tracked links,
// an open pixel and one-click unsubscribe headers.
//
// It uses the standard library's net/smtp rather than a mail library: the
// pool issues MAIL, RCPT and DATA itself, so it knows exactly which stage a
// reply belongs to (errors.go), and the MIME it writes is small, fixed and
// deterministic under test.
package email

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zeayush/notification-system-go/internal/provider"
)

// Headers the builder may add. Anything else is refused, so nothing a
// template produces can become a header.
var extraHeaders = map[string]bool{
	"List-Unsubscribe":      true,
	"List-Unsubscribe-Post": true,
}

// envelope is everything about a message that isn't its content.
type envelope struct {
	From       *mail.Address
	To         *mail.Address
	MessageID  string // with the angle brackets
	DeliveryID string
	Date       time.Time
	// Boundary is the multipart boundary; empty means a random one. Tests
	// fix it.
	Boundary string
}

var errHeaderValue = errors.New("header value contains a line break")

// oneLine folds line breaks into spaces. A rendered subject is template
// output; a newline in it must not start a new header.
var oneLine = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ")

// buildMessage writes the RFC 5322 message: multipart/alternative (text,
// then HTML: the last part is the preferred one) or text/plain alone, each
// part quoted-printable. Lines end in CRLF.
//
// Headers: Message-ID is <delivery_id@domain>, the provider message ID that
// bounces are matched on (PLAN §23); Auto-Submitted stops auto-responders
// replying (RFC 3834); X-Notify-Delivery-ID is for finding a message in
// Mailpit.
func buildMessage(env envelope, c *provider.EmailContent) ([]byte, error) {
	var out bytes.Buffer
	h := [][2]string{
		{"From", env.From.String()},
		{"To", env.To.String()},
		{"Subject", mime.QEncoding.Encode("utf-8", oneLine.Replace(c.Subject))},
		{"Date", env.Date.Format(time.RFC1123Z)},
		{"Message-ID", env.MessageID},
		{"MIME-Version", "1.0"},
		{"Auto-Submitted", "auto-generated"},
		{"X-Notify-Delivery-ID", env.DeliveryID},
	}
	for _, k := range slices.Sorted(maps.Keys(c.Headers)) {
		v := c.Headers[k]
		if !extraHeaders[k] {
			return nil, fmt.Errorf("header %q is not allowed", k)
		}
		if strings.ContainsAny(v, "\r\n") {
			return nil, fmt.Errorf("%s: %w", k, errHeaderValue)
		}
		h = append(h, [2]string{k, v})
	}

	if c.HTML == "" {
		h = append(h,
			[2]string{"Content-Type", "text/plain; charset=utf-8"},
			[2]string{"Content-Transfer-Encoding", "quoted-printable"})
		writeHeaders(&out, h)
		if err := writeQP(&out, c.Text); err != nil {
			return nil, err
		}
		return out.Bytes(), nil
	}

	mw := multipart.NewWriter(&out)
	if env.Boundary != "" {
		if err := mw.SetBoundary(env.Boundary); err != nil {
			return nil, fmt.Errorf("boundary: %w", err)
		}
	}
	h = append(h, [2]string{"Content-Type", mime.FormatMediaType("multipart/alternative", map[string]string{"boundary": mw.Boundary()})})
	writeHeaders(&out, h)
	for _, p := range []struct{ typ, body string }{
		{"text/plain; charset=utf-8", c.Text},
		{"text/html; charset=utf-8", c.HTML},
	} {
		pw, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {p.typ},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return nil, fmt.Errorf("mime part: %w", err)
		}
		if err := writeQP(pw, p.body); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, fmt.Errorf("mime close: %w", err)
	}
	return out.Bytes(), nil
}

func writeHeaders(out *bytes.Buffer, h [][2]string) {
	for _, kv := range h {
		out.WriteString(kv[0])
		out.WriteString(": ")
		out.WriteString(kv[1])
		out.WriteString("\r\n")
	}
	out.WriteString("\r\n")
}

// writeQP writes s quoted-printable. The encoder turns line breaks into CRLF
// and wraps lines at 76 characters, so a one-line HTML body stays under
// SMTP's 998-byte line limit.
func writeQP(w io.Writer, s string) error {
	qp := quotedprintable.NewWriter(w)
	if _, err := io.WriteString(qp, s); err != nil {
		return fmt.Errorf("quoted-printable: %w", err)
	}
	if err := qp.Close(); err != nil {
		return fmt.Errorf("quoted-printable: %w", err)
	}
	return nil
}

// addressRe matches anything address-shaped in an SMTP reply.
var addressRe = regexp.MustCompile(`[^\s<>"'()\[\],;:]+@[^\s<>"'()\[\],;:]+`)

// redactAddresses removes addresses from an SMTP reply before it is stored
// as last_error: servers echo the recipient ("<a@b.c>: Recipient address
// rejected"), and addresses never go into history (A12).
func redactAddresses(s string) string {
	return addressRe.ReplaceAllString(s, "[address]")
}
