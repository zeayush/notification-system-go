package queue_test

import (
	"testing"
	"time"

	"github.com/zeayush/notification-system-go/internal/provider"
)

func TestChaos_SetReadClear(t *testing.T) {
	t.Parallel()
	q, rdb := newQueue(t)
	ctx := t.Context()

	if s, err := q.Chaos(ctx, "msg91"); err != nil || s.Active() {
		t.Fatalf("unset = %+v, %v; want none", s, err)
	}
	want := provider.ChaosSettings{ErrorRate: 0.25, Latency: 1500 * time.Millisecond}
	if err := q.SetChaos(ctx, "msg91", want); err != nil {
		t.Fatal(err)
	}
	if s, err := q.Chaos(ctx, "msg91"); err != nil || s != want {
		t.Fatalf("read %+v, %v; want %+v", s, err, want)
	}
	all, err := q.AllChaos(ctx, []string{"msg91", "twilio"})
	if err != nil || all["msg91"] != want || all["twilio"].Active() {
		t.Fatalf("all = %+v, %v", all, err)
	}

	if err := q.SetChaos(ctx, "msg91", provider.ChaosSettings{}); err != nil {
		t.Fatal(err)
	}
	if n, _ := rdb.Exists(ctx, "chaos:msg91").Result(); n != 0 {
		t.Error("zero settings left the key behind")
	}
}

func TestChaos_RejectsGarbage(t *testing.T) {
	t.Parallel()
	q, rdb := newQueue(t)
	rdb.HSet(t.Context(), "chaos:fcm", "error_rate", "lots")
	if _, err := q.Chaos(t.Context(), "fcm"); err == nil {
		t.Fatal("accepted error_rate=lots")
	}
}
