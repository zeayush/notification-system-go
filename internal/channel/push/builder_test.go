package push

import (
	"bytes"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/template"
	"github.com/zeayush/notification-system-go/internal/tracking"
	"github.com/zeayush/notification-system-go/internal/worker"
)

func newTestBuilder(t *testing.T) (Builder, *tracking.Signer) {
	t.Helper()
	s, err := tracking.NewSigner(map[byte][]byte{1: bytes.Repeat([]byte{5}, tracking.KeySize)}, 1)
	if err != nil {
		t.Fatal(err)
	}
	links, err := tracking.NewLinks(s, "https://notify.example")
	if err != nil {
		t.Fatal(err)
	}
	return NewBuilder(worker.BaseBuilder{}, links), s
}

func pushDelivery() domain.ClaimedDelivery {
	return domain.ClaimedDelivery{
		Delivery: domain.Delivery{ID: uuid.Must(uuid.NewV7()), Channel: domain.ChannelPush},
		Devices:  []domain.Device{{ID: uuid.New(), Platform: domain.PlatformWeb, Token: "t"}},
	}
}

func TestBuilder_AddsReceiptTokenAndTracksTheLink(t *testing.T) {
	t.Parallel()
	b, s := newTestBuilder(t)
	d := pushDelivery()
	target := "https://hotel.example/pay/R5?src=push"
	m, err := b.Build(d, template.Rendered{Title: "Pay now", Body: "Your hold ends soon", Link: target})
	if err != nil {
		t.Fatal(err)
	}
	p := m.Push
	if id, err := s.Verify(tracking.PurposePushReceipt, p.Data["rt"]); err != nil || id != d.ID {
		t.Errorf("rt %q: %v, %v", p.Data["rt"], id, err)
	}
	if p.Data["delivery_id"] != d.ID.String() {
		t.Errorf("delivery_id = %q", p.Data["delivery_id"])
	}
	u, err := url.Parse(p.Link)
	if err != nil || !strings.HasPrefix(p.Link, "https://notify.example/t/c/") ||
		u.Query().Get("u") != target || !s.VerifyLink(d.ID, target, u.Query().Get("s")) {
		t.Errorf("link %q not a valid tracked link to %q", p.Link, target)
	}
}

func TestBuilder_LeavesDeepLinksAndNoLinkAlone(t *testing.T) {
	t.Parallel()
	b, _ := newTestBuilder(t)
	for _, link := range []string{"", "hotel://booking/R5", "/relative"} {
		m, err := b.Build(pushDelivery(), template.Rendered{Title: "t", Body: "b", Link: link})
		if err != nil {
			t.Fatal(err)
		}
		if m.Push.Link != link {
			t.Errorf("link %q became %q", link, m.Push.Link)
		}
	}
}
