package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"strings"
	"sync"

	"github.com/emersion/go-smtp"
)

// The sink's SMTP server: the email channel's fake provider for smoke tests
// and benchmarks, where Mailpit's UI isn't wanted and the ledger is.
//
//   - Every accepted message is recorded in the ledger under the delivery ID
//     in its Message-ID (<delivery_id@domain>), as the generic endpoint does.
//   - A recipient whose local part starts with "bounce" is refused with
//     550 5.1.1, the reply the email channel suppresses an address for.
//   - The "smtp" knob rejects messages at DATA: error_status is the SMTP
//     reply code (default 421, "closing the session").
//   - GET /smtp/messages/{delivery_id} returns the decoded message, so the
//     smoke test can find the tracking pixel, links and List-Unsubscribe.
const (
	maxSMTPMessage = 4 << 20
	// keptMessages bounds the decoded messages kept for /smtp/messages: a
	// benchmark sends a million, and only the ledger needs all of them.
	keptMessages = 10_000
)

var errNoMessageID = &smtp.SMTPError{
	Code: 554, EnhancedCode: smtp.EnhancedCode{5, 6, 0}, Message: "Message-ID <delivery_id@domain> required",
}

// captured is a decoded message.
type captured struct {
	MessageID string            `json:"message_id"`
	From      string            `json:"from"`
	To        []string          `json:"to"`
	Subject   string            `json:"subject"`
	Headers   map[string]string `json:"headers"` // List-Unsubscribe, List-Unsubscribe-Post, Auto-Submitted
	Text      string            `json:"text"`
	HTML      string            `json:"html"`
}

// mailbox keeps the last keptMessages captured messages by delivery ID.
type mailbox struct {
	mu    sync.Mutex
	byID  map[string]captured
	order []string
}

func newMailbox() *mailbox { return &mailbox{byID: map[string]captured{}} }

func (m *mailbox) put(id string, c captured) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.byID[id]; !ok {
		m.order = append(m.order, id)
	}
	m.byID[id] = c
	if len(m.order) > keptMessages {
		delete(m.byID, m.order[0])
		m.order = m.order[1:]
	}
}

func (m *mailbox) get(id string) (captured, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.byID[id]
	return c, ok
}

func (m *mailbox) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /smtp/messages/{id}", func(w http.ResponseWriter, r *http.Request) {
		c, ok := m.get(r.PathValue("id"))
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such message"})
			return
		}
		writeJSON(w, http.StatusOK, c)
	})
}

// newSMTPServer returns the SMTP server; the caller listens and closes.
func newSMTPServer(addr string, l *ledger, k *knobs, mb *mailbox) *smtp.Server {
	s := smtp.NewServer(&smtpBackend{l: l, k: k, mb: mb})
	s.Addr = addr
	s.Domain = "sink.local"
	s.MaxMessageBytes = maxSMTPMessage
	s.MaxRecipients = 1 // the email channel sends one recipient per message
	return s
}

type smtpBackend struct {
	l  *ledger
	k  *knobs
	mb *mailbox
}

// NewSession implements smtp.Backend.
func (b *smtpBackend) NewSession(*smtp.Conn) (smtp.Session, error) {
	return &smtpSession{b: b}, nil
}

type smtpSession struct {
	b    *smtpBackend
	from string
	to   []string
}

func (s *smtpSession) Mail(from string, _ *smtp.MailOptions) error {
	s.from = from
	return nil
}

func (s *smtpSession) Rcpt(to string, _ *smtp.RcptOptions) error {
	if strings.HasPrefix(strings.ToLower(to), "bounce") {
		return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 1, 1}, Message: "No such user"}
	}
	s.to = append(s.to, to)
	return nil
}

func (s *smtpSession) Data(r io.Reader) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return err // go-smtp answers the client
	}
	if status := s.b.k.apply(context.Background(), "smtp"); status != 0 {
		code := status
		if s.b.k.get("smtp").ErrorStatus == 0 {
			code = 421
		}
		// X.3.0: "other or undefined mail system status".
		return &smtp.SMTPError{Code: code, EnhancedCode: smtp.EnhancedCode{code / 100, 3, 0}, Message: "injected failure"}
	}
	c, id, err := decode(raw)
	if err != nil {
		return errNoMessageID
	}
	c.From, c.To = s.from, s.to
	s.b.l.record(id)
	s.b.mb.put(id, c)
	return nil
}

func (s *smtpSession) Reset() {
	s.from, s.to = "", nil
}

func (s *smtpSession) Logout() error { return nil }

// decode parses raw and returns it with the delivery ID from its Message-ID.
func decode(raw []byte) (captured, string, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return captured{}, "", err
	}
	h := msg.Header
	msgID := h.Get("Message-ID")
	id, _, ok := strings.Cut(strings.Trim(msgID, "<>"), "@")
	if !ok || id == "" {
		return captured{}, "", errors.New("no <id@domain> Message-ID")
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(h.Get("Subject"))
	if err != nil {
		subject = h.Get("Subject")
	}
	c := captured{MessageID: msgID, Subject: subject, Headers: map[string]string{}}
	for _, k := range []string{"List-Unsubscribe", "List-Unsubscribe-Post", "Auto-Submitted"} {
		if v := h.Get(k); v != "" {
			c.Headers[k] = v
		}
	}

	mt, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil || !strings.HasPrefix(mt, "multipart/") {
		// A single text part. net/mail leaves the transfer encoding alone.
		c.Text = string(decodeSingle(h.Get("Content-Transfer-Encoding"), msg.Body))
		return c, id, nil //nolint:nilerr // no usable Content-Type means plain text (RFC 2045 §5.2)
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	for {
		p, err := mr.NextPart()
		if err != nil {
			break // io.EOF, or a malformed tail: keep what was read
		}
		body, _ := io.ReadAll(p) // quoted-printable is decoded by the reader
		switch ct, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type")); ct {
		case "text/plain":
			c.Text = string(body)
		case "text/html":
			c.HTML = string(body)
		}
	}
	return c, id, nil //nolint:nilerr // the loop ends on io.EOF or a malformed tail; both keep what was read
}

// decodeSingle decodes a non-multipart body's transfer encoding.
func decodeSingle(cte string, body io.Reader) []byte {
	if strings.EqualFold(cte, "quoted-printable") {
		body = quotedprintable.NewReader(body)
	}
	b, _ := io.ReadAll(body)
	return b
}
