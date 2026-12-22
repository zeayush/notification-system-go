package email

import (
	"bytes"
	"html"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/template"
	"github.com/zeayush/notification-system-go/internal/tracking"
	"github.com/zeayush/notification-system-go/internal/worker"
)

const publicURL = "https://notify.example"

func newTestBuilder(t *testing.T) (Builder, *tracking.Signer) {
	t.Helper()
	s, err := tracking.NewSigner(map[byte][]byte{1: bytes.Repeat([]byte{9}, tracking.KeySize)}, 1)
	if err != nil {
		t.Fatal(err)
	}
	links, err := tracking.NewLinks(s, publicURL+"/")
	if err != nil {
		t.Fatal(err)
	}
	return NewBuilder(worker.BaseBuilder{}, links), s
}

func emailDelivery(mandatory bool) domain.ClaimedDelivery {
	return domain.ClaimedDelivery{
		Delivery: domain.Delivery{
			ID:      uuid.Must(uuid.NewV7()),
			Channel: domain.ChannelEmail,
			Address: "guest@example.com",
		},
		Mandatory: mandatory,
	}
}

// rendered is what the layout produces: content links, and the unsubscribe
// link the layout prints from meta.unsubscribe_url when it is set.
func rendered(unsubscribe string) template.Rendered {
	body := `<html><body><p><a href="https://hotel.example/booking/42?ref=email&amp;x=1">View booking</a>
<a href="mailto:help@hotel.example">Email us</a></p>`
	if unsubscribe != "" {
		body += `<p><a href="` + html.EscapeString(unsubscribe) + `">Unsubscribe</a></p>`
	}
	body += `</body></html>`
	return template.Rendered{Subject: "Booked", Text: "View: https://hotel.example/booking/42", HTML: body}
}

var hrefRe = regexp.MustCompile(`href="([^"]*)"`)

func hrefs(s string) []string {
	var out []string
	for _, m := range hrefRe.FindAllStringSubmatch(s, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

func TestBuilder_NonMandatory(t *testing.T) {
	t.Parallel()
	b, s := newTestBuilder(t)
	d := emailDelivery(false)
	meta := b.Meta(d)
	if meta.DeliveryID != d.ID.String() || !strings.HasPrefix(meta.UnsubscribeURL, publicURL+"/u/") {
		t.Fatalf("meta = %+v", meta)
	}
	if id, err := s.Verify(tracking.PurposeUnsubscribe, strings.TrimPrefix(meta.UnsubscribeURL, publicURL+"/u/")); err != nil || id != d.ID {
		t.Errorf("unsubscribe token: %v, %v", id, err)
	}

	m, err := b.Build(d, rendered(meta.UnsubscribeURL))
	if err != nil {
		t.Fatal(err)
	}
	e := m.Email
	// The header and the template's link come from one rule, so they agree.
	if e.Headers["List-Unsubscribe"] != "<"+meta.UnsubscribeURL+">" ||
		e.Headers["List-Unsubscribe-Post"] != "List-Unsubscribe=One-Click" {
		t.Errorf("headers = %v", e.Headers)
	}

	links := hrefs(e.HTML)
	if len(links) != 3 {
		t.Fatalf("links = %v", links)
	}
	// The content link is tracked, and its signature verifies.
	u, err := url.Parse(links[0])
	if err != nil || !strings.HasPrefix(links[0], publicURL+"/t/c/") {
		t.Fatalf("content link %q not tracked", links[0])
	}
	id, err := s.Verify(tracking.PurposeClick, strings.TrimPrefix(u.Path, "/t/c/"))
	target := u.Query().Get("u")
	if err != nil || id != d.ID || target != "https://hotel.example/booking/42?ref=email&x=1" ||
		!s.VerifyLink(id, target, u.Query().Get("s")) {
		t.Errorf("click link %q: id %v target %q err %v", links[0], id, target, err)
	}
	// mailto isn't trackable; the unsubscribe link is already ours.
	if links[1] != "mailto:help@hotel.example" || links[2] != meta.UnsubscribeURL {
		t.Errorf("untracked links = %v", links[1:])
	}

	pixel := publicURL + "/t/o/" + s.Token(tracking.PurposeOpen, d.ID) + ".gif"
	if !strings.Contains(e.HTML, pixel) || strings.Index(e.HTML, pixel) > strings.Index(e.HTML, "</body>") {
		t.Errorf("no pixel before </body> in %s", e.HTML)
	}
	if e.Text != "View: https://hotel.example/booking/42" {
		t.Errorf("text part changed: %q", e.Text)
	}
}

func TestBuilder_MandatoryHasNoUnsubscribe(t *testing.T) {
	t.Parallel()
	b, _ := newTestBuilder(t)
	d := emailDelivery(true)
	if u := b.Meta(d).UnsubscribeURL; u != "" {
		t.Fatalf("mandatory meta unsubscribe URL = %q", u)
	}
	m, err := b.Build(d, rendered(""))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Email.Headers) != 0 {
		t.Errorf("headers = %v; want none", m.Email.Headers)
	}
	if strings.Contains(m.Email.HTML, "/u/") {
		t.Errorf("an unsubscribe link in a mandatory email: %s", m.Email.HTML)
	}
	if !strings.Contains(m.Email.HTML, "/t/o/") {
		t.Error("mandatory emails are still open-tracked")
	}
}

func TestBuilder_OtherChannels(t *testing.T) {
	t.Parallel()
	b, _ := newTestBuilder(t)
	d := emailDelivery(false)
	d.Channel = domain.ChannelSMS
	d.Address = "+919876543210"
	if u := b.Meta(d).UnsubscribeURL; u != "" {
		t.Errorf("SMS meta unsubscribe URL = %q", u)
	}
	m, err := b.Build(d, template.Rendered{Body: "hi"})
	if err != nil || m.SMS == nil || m.Email != nil {
		t.Errorf("SMS built as %+v, %v", m, err)
	}
}
