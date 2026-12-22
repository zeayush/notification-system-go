package tracking_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/tracking"
)

func TestLinks(t *testing.T) {
	t.Parallel()
	s := signer(t, 1, 1)
	l, err := tracking.NewLinks(s, "https://notify.example/")
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.Must(uuid.NewV7())

	open := l.Open(id)
	tok, ok := strings.CutSuffix(strings.TrimPrefix(open, "https://notify.example/t/o/"), ".gif")
	if got, err := s.Verify(tracking.PurposeOpen, tok); !ok || err != nil || got != id {
		t.Errorf("open URL %q", open)
	}

	unsub := l.Unsubscribe(id)
	if got, err := s.Verify(tracking.PurposeUnsubscribe, strings.TrimPrefix(unsub, "https://notify.example/u/")); err != nil || got != id {
		t.Errorf("unsubscribe URL %q", unsub)
	}

	target := "https://hotel.example/pay/R1?a=1&b=two words"
	click, err := url.Parse(l.Click(id, target))
	if err != nil || click.Host != "notify.example" {
		t.Fatalf("click URL %v, %v", click, err)
	}
	got, err := s.Verify(tracking.PurposeClick, strings.TrimPrefix(click.Path, "/t/c/"))
	q := click.Query()
	if err != nil || got != id || q.Get("u") != target || !s.VerifyLink(id, target, q.Get("s")) {
		t.Errorf("click URL %v: id %v err %v", click, got, err)
	}
}

func TestNewLinks_Validates(t *testing.T) {
	t.Parallel()
	s := signer(t, 1, 1)
	for _, u := range []string{"", "notify.example", "ftp://notify.example", "https://"} {
		if _, err := tracking.NewLinks(s, u); err == nil {
			t.Errorf("PUBLIC_URL %q accepted", u)
		}
	}
	if _, err := tracking.NewLinks(nil, "https://notify.example"); err == nil {
		t.Error("nil signer accepted")
	}
}
