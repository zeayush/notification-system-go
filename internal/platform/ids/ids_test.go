package ids_test

import (
	"testing"

	"github.com/zeayush/notification-system-go/internal/platform/ids"
)

func TestSeq_IsReadableAndValid(t *testing.T) {
	t.Parallel()
	var s ids.Seq
	first, second := s.New(), s.New()
	if got := first.String(); got != "00000000-0000-7000-8000-000000000001" {
		t.Errorf("first = %s", got)
	}
	if got := second.String(); got != "00000000-0000-7000-8000-000000000002" {
		t.Errorf("second = %s", got)
	}
	if first.Version() != 7 {
		t.Errorf("version = %d; want 7", first.Version())
	}
}

func TestV7_IsTimeOrdered(t *testing.T) {
	t.Parallel()
	var g ids.V7
	prev := g.New()
	for range 1000 {
		next := g.New()
		if next.String() <= prev.String() {
			t.Fatalf("%s not after %s", next, prev)
		}
		prev = next
	}
}
