package email

import (
	"errors"
	"io"
	"net/textproto"
	"strings"
	"testing"

	"github.com/zeayush/notification-system-go/internal/provider"
)

// One recorded reply per row of the table in errors.go.
func TestClassify(t *testing.T) {
	t.Parallel()
	reply := func(code int, msg string) error { return &textproto.Error{Code: code, Msg: msg} }
	cases := []struct {
		name     string
		stage    stage
		err      error
		kind     provider.Kind
		code     string
		reusable bool
	}{
		{"unknown user", stageRcpt, reply(550, "5.1.1 <a@b.c>: Recipient address rejected: User unknown"), provider.KindInvalidAddress, "smtp_5xx_rcpt", true},
		{"bad syntax", stageRcpt, reply(553, "5.1.3 Bad recipient address syntax"), provider.KindInvalidAddress, "smtp_5xx_rcpt", true},
		{"550 without enhanced code", stageRcpt, reply(550, "No such user here"), provider.KindInvalidAddress, "smtp_5xx_rcpt", true},
		{"relay denied is policy", stageRcpt, reply(554, "5.7.1 <a@b.c>: Relay access denied"), provider.KindPermanent, "smtp_5xx", true},
		{"mailbox full", stageRcpt, reply(552, "5.2.2 Mailbox full"), provider.KindPermanent, "smtp_5xx", true},
		{"552 without code", stageRcpt, reply(552, "Message too big"), provider.KindPermanent, "smtp_5xx", true},
		{"sender rejected", stageMail, reply(553, "5.1.8 Sender address rejected"), provider.KindPermanent, "smtp_5xx", true},
		{"content rejected", stageData, reply(554, "5.7.1 Message rejected as spam"), provider.KindPermanent, "smtp_5xx", true},
		{"greylisted", stageRcpt, reply(451, "4.7.1 Greylisted, try again later"), provider.KindRetryable, "smtp_4xx", true},
		{"mailbox busy", stageData, reply(450, "4.2.1 Mailbox busy"), provider.KindRetryable, "smtp_4xx", true},
		{"service closing", stageRcpt, reply(421, "4.3.2 Service shutting down"), provider.KindRetryable, "smtp_4xx", false},
		{"auth failure", stageConn, reply(535, "5.7.8 Authentication credentials invalid"), provider.KindRetryable, "smtp_conn", false},
		{"eof", stageData, io.EOF, provider.KindRetryable, "smtp_conn", false},
		{"unexpected 3xx", stageMail, reply(354, "Start mail input"), provider.KindRetryable, "smtp_conn", false},
	}
	for _, c := range cases {
		reusable, perr := classify(c.stage, c.err)
		var pe *provider.Error
		if !errors.As(perr, &pe) {
			t.Fatalf("%s: %v is not a *provider.Error", c.name, perr)
		}
		if pe.Kind != c.kind || pe.Code != c.code || reusable != c.reusable {
			t.Errorf("%s: %v %s reusable %v; want %v %s reusable %v", c.name, pe.Kind, pe.Code, reusable, c.kind, c.code, c.reusable)
		}
		if strings.Contains(perr.Error(), "a@b.c") {
			t.Errorf("%s: the address leaked into %q", c.name, perr)
		}
	}
}
