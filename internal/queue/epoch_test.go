package queue_test

import "testing"

func TestEpoch(t *testing.T) {
	t.Parallel()
	q, _ := newQueue(t)
	ctx := t.Context()

	if _, ok, err := q.Epoch(ctx); err != nil || ok {
		t.Fatalf("Epoch on an empty Redis = ok %v, %v; want missing", ok, err)
	}
	if got, err := q.InitEpoch(ctx, "first"); err != nil || got != "first" {
		t.Fatalf("InitEpoch(first) = %q, %v", got, err)
	}
	// A second sweeper with another candidate adopts the stored epoch.
	if got, err := q.InitEpoch(ctx, "second"); err != nil || got != "first" {
		t.Fatalf("InitEpoch(second) = %q, %v; want first", got, err)
	}
	if got, ok, err := q.Epoch(ctx); err != nil || !ok || got != "first" {
		t.Fatalf("Epoch = %q, %v, %v; want first", got, ok, err)
	}
}
