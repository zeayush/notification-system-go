package main

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/emersion/go-smtp"
)

const testMessage = "From: Notify <no-reply@notify.local>\r\n" +
	"To: <guest@example.com>\r\n" +
	"Subject: =?utf-8?q?Booking_confirmed_=E2=80=93_R=C3=A9sidence?=\r\n" +
	"Message-ID: <0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b@notify.local>\r\n" +
	"List-Unsubscribe: <https://notify.example/u/tok>\r\n" +
	"List-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/alternative; boundary=b\r\n" +
	"\r\n" +
	"--b\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"R=C3=A9sidence\r\n" +
	"--b\r\n" +
	"Content-Type: text/html; charset=utf-8\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"<a href=3D\"https://notify.example/t/c/x?s=3D1&amp;u=3Dy\">go</a>\r\n" +
	"--b--\r\n"

func newTestSession() (*smtpSession, *ledger, *knobs, *mailbox) {
	l, k, mb := newLedger(), newKnobs(), newMailbox()
	return &smtpSession{b: &smtpBackend{l: l, k: k, mb: mb}}, l, k, mb
}

func TestSMTPSession_RecordsAndDecodes(t *testing.T) {
	t.Parallel()
	s, l, _, mb := newTestSession()
	if err := s.Mail("no-reply@notify.local", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Rcpt("guest@example.com", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Data(strings.NewReader(testMessage)); err != nil {
		t.Fatal(err)
	}
	if sum := l.summary(); sum.Received != 1 || sum.Unique != 1 {
		t.Errorf("ledger %+v", sum)
	}
	c, ok := mb.get("0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b")
	if !ok {
		t.Fatal("message not captured under its delivery ID")
	}
	if c.Subject != "Booking confirmed – Résidence" || c.Text != "Résidence" ||
		c.HTML != `<a href="https://notify.example/t/c/x?s=1&amp;u=y">go</a>` ||
		c.Headers["List-Unsubscribe"] != "<https://notify.example/u/tok>" ||
		c.From != "no-reply@notify.local" || len(c.To) != 1 {
		t.Errorf("captured %+v", c)
	}
}

func TestSMTPSession_BounceRecipient(t *testing.T) {
	t.Parallel()
	s, _, _, _ := newTestSession()
	err := s.Rcpt("bounce-1@example.com", nil)
	var se *smtp.SMTPError
	if !errors.As(err, &se) || se.Code != 550 || se.EnhancedCode != (smtp.EnhancedCode{5, 1, 1}) {
		t.Errorf("%v; want 550 5.1.1", err)
	}
}

func TestSMTPSession_KnobRejectsWithoutRecording(t *testing.T) {
	t.Parallel()
	s, l, k, _ := newTestSession()
	k.m["smtp"] = knob{ErrorRate: 1}
	err := s.Data(strings.NewReader(testMessage))
	var se *smtp.SMTPError
	if !errors.As(err, &se) || se.Code != 421 {
		t.Errorf("%v; want 421", err)
	}
	k.m["smtp"] = knob{ErrorRate: 1, ErrorStatus: 554}
	if err := s.Data(strings.NewReader(testMessage)); !errors.As(err, &se) || se.Code != 554 {
		t.Errorf("%v; want 554", err)
	}
	if sum := l.summary(); sum.Received != 0 {
		t.Errorf("a rejected message was recorded: %+v", sum)
	}
}

func TestSMTPSession_RequiresOurMessageID(t *testing.T) {
	t.Parallel()
	s, l, _, _ := newTestSession()
	noID := strings.Replace(testMessage, "Message-ID: <0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b@notify.local>\r\n", "", 1)
	if err := s.Data(strings.NewReader(noID)); err == nil {
		t.Error("a message without a Message-ID was accepted")
	}
	if l.summary().Received != 0 {
		t.Error("it was recorded")
	}
}

func TestMailboxIsBounded(t *testing.T) {
	t.Parallel()
	mb := newMailbox()
	for i := range keptMessages + 5 {
		mb.put(strconv.Itoa(i), captured{})
	}
	if len(mb.byID) != keptMessages || len(mb.order) != keptMessages {
		t.Errorf("%d kept; want %d", len(mb.byID), keptMessages)
	}
	if _, ok := mb.get("0"); ok {
		t.Error("the oldest message wasn't evicted")
	}
	if _, ok := mb.get(strconv.Itoa(keptMessages + 4)); !ok {
		t.Error("the newest message is missing")
	}
}
