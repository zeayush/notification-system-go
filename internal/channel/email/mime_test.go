package email

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/zeayush/notification-system-go/internal/provider"
)

func testEnvelope() envelope {
	return envelope{
		From:       &mail.Address{Name: "Notify", Address: "no-reply@notify.local"},
		To:         &mail.Address{Address: "guest@example.com"},
		MessageID:  "<0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b@notify.local>",
		DeliveryID: "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b",
		Date:       time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
		Boundary:   "notify-test-boundary",
	}
}

func parse(t *testing.T, raw []byte) *mail.Message {
	t.Helper()
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("not a parsable message: %v\n%s", err, raw)
	}
	return msg
}

func TestBuildMessage_MultipartRoundTrips(t *testing.T) {
	t.Parallel()
	c := &provider.EmailContent{
		Subject: "Booking confirmed – Résidence Lumière",
		Text:    "Hi Asha,\nyour room is booked.\n.\nA line that is just a dot, above.",
		// One long line: quoted-printable must wrap it under SMTP's limit.
		HTML: `<p style="color:#333">` + strings.Repeat("Résidence ", 300) + `</p>`,
		Headers: map[string]string{
			"List-Unsubscribe":      "<https://notify.example/u/token>",
			"List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
		},
	}
	raw, err := buildMessage(testEnvelope(), c)
	if err != nil {
		t.Fatal(err)
	}

	if bare := bytes.Count(raw, []byte("\n")) - bytes.Count(raw, []byte("\r\n")); bare != 0 {
		t.Errorf("%d bare LFs; every line must end in CRLF", bare)
	}
	for i, line := range strings.Split(string(raw), "\r\n") {
		if len(line) > 998 {
			t.Errorf("line %d is %d bytes; SMTP allows 998", i, len(line))
		}
	}

	msg := parse(t, raw)
	h := msg.Header
	want := map[string]string{
		"Message-ID":            "<0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b@notify.local>",
		"X-Notify-Delivery-Id":  "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b",
		"Auto-Submitted":        "auto-generated",
		"Mime-Version":          "1.0",
		"List-Unsubscribe":      "<https://notify.example/u/token>",
		"List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
		"Date":                  "Fri, 01 May 2026 12:00:00 +0000",
	}
	for k, v := range want {
		if got := h.Get(k); got != v {
			t.Errorf("%s = %q; want %q", k, got, v)
		}
	}
	if from, err := h.AddressList("From"); err != nil || from[0].Name != "Notify" || from[0].Address != "no-reply@notify.local" {
		t.Errorf("From = %v, %v", from, err)
	}
	if subj, err := new(mime.WordDecoder).DecodeHeader(h.Get("Subject")); err != nil || subj != c.Subject {
		t.Errorf("Subject decodes to %q, %v", subj, err)
	}

	mt, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil || mt != "multipart/alternative" {
		t.Fatalf("Content-Type %q, %v", h.Get("Content-Type"), err)
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	// multipart.Reader decodes quoted-printable itself. The encoder wrote
	// line breaks as CRLF.
	for _, wantPart := range []struct{ typ, body string }{
		{"text/plain; charset=utf-8", strings.ReplaceAll(c.Text, "\n", "\r\n")},
		{"text/html; charset=utf-8", c.HTML},
	} {
		p, err := mr.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(p)
		if err != nil {
			t.Fatal(err)
		}
		if p.Header.Get("Content-Type") != wantPart.typ || string(body) != wantPart.body {
			t.Errorf("part %s: got %q", wantPart.typ, body)
		}
	}
	if _, err := mr.NextPart(); !errors.Is(err, io.EOF) {
		t.Errorf("a third part: %v", err)
	}
}

func TestBuildMessage_IsDeterministic(t *testing.T) {
	t.Parallel()
	c := &provider.EmailContent{Subject: "Hi", Text: "t", HTML: "<p>h</p>", Headers: map[string]string{
		"List-Unsubscribe-Post": "List-Unsubscribe=One-Click", "List-Unsubscribe": "<https://x/u/t>",
	}}
	a, err := buildMessage(testEnvelope(), c)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := buildMessage(testEnvelope(), c)
	if !bytes.Equal(a, b) {
		t.Error("two builds of one message differ (header order must not follow map order)")
	}
}

func TestBuildMessage_TextOnly(t *testing.T) {
	t.Parallel()
	raw, err := buildMessage(testEnvelope(), &provider.EmailContent{Subject: "Hi", Text: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	msg := parse(t, raw)
	if ct := msg.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	if h := msg.Header.Get("List-Unsubscribe"); h != "" {
		t.Errorf("List-Unsubscribe = %q without a builder header", h)
	}
}

func TestBuildMessage_NoHeaderInjection(t *testing.T) {
	t.Parallel()
	raw, err := buildMessage(testEnvelope(), &provider.EmailContent{Subject: "Hi\r\nBcc: victim@example.com", Text: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if h := parse(t, raw).Header; h.Get("Bcc") != "" {
		t.Errorf("a subject line break created a Bcc header")
	}

	for name, headers := range map[string]map[string]string{
		"unknown header":     {"Bcc": "victim@example.com"},
		"line break in value": {"List-Unsubscribe": "<https://x>\r\nBcc: victim@example.com"},
	} {
		if _, err := buildMessage(testEnvelope(), &provider.EmailContent{Subject: "Hi", Text: "t", Headers: headers}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRedactAddresses(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"5.1.1 <guest@example.com>: Recipient address rejected": "5.1.1 <[address]>: Recipient address rejected",
		"user Guest.Name+tag@sub.example.co.in unknown":          "user [address] unknown",
		"4.7.0 Try again later":                                  "4.7.0 Try again later",
	}
	for in, want := range cases {
		if got := redactAddresses(in); got != want {
			t.Errorf("redactAddresses(%q) = %q; want %q", in, got, want)
		}
	}
}
