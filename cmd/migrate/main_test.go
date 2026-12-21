package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/zeayush/notification-system-go/internal/apikey"
	"github.com/zeayush/notification-system-go/internal/config"
	"github.com/zeayush/notification-system-go/internal/domain"
)

type fakeAdminStore struct {
	has     bool
	created [][32]byte
	err     error
}

func (f *fakeAdminStore) HasAdminClient(context.Context) (bool, error) { return f.has, nil }

func (f *fakeAdminStore) CreateClient(_ context.Context, _ string, _ []domain.Scope, h [32]byte) (domain.Client, error) {
	if f.err != nil {
		return domain.Client{}, f.err
	}
	f.created = append(f.created, h)
	return domain.Client{}, nil
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestBootstrapAdmin_GeneratesAndPrintsOnce(t *testing.T) {
	t.Parallel()
	st := &fakeAdminStore{}
	var out bytes.Buffer
	if err := bootstrapAdmin(t.Context(), st, "", &out, discard()); err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(out.String())
	key := fields[len(fields)-1]
	if !apikey.WellFormed(key) || len(st.created) != 1 || st.created[0] != apikey.Hash(key) {
		t.Fatalf("printed %q, stored %d hashes", out.String(), len(st.created))
	}
}

func TestBootstrapAdmin_UsesConfiguredKeyWithoutPrinting(t *testing.T) {
	t.Parallel()
	key, hash := apikey.Generate()
	st := &fakeAdminStore{}
	var out bytes.Buffer
	if err := bootstrapAdmin(t.Context(), st, config.Secret(key), &out, discard()); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 || len(st.created) != 1 || st.created[0] != hash {
		t.Fatalf("printed %q, created %v", out.String(), st.created)
	}
}

func TestBootstrapAdmin_SkipsWhenAdminExists(t *testing.T) {
	t.Parallel()
	st := &fakeAdminStore{has: true}
	if err := bootstrapAdmin(t.Context(), st, "", &bytes.Buffer{}, discard()); err != nil || len(st.created) != 0 {
		t.Fatalf("err %v, created %d", err, len(st.created))
	}
}

func TestBootstrapAdmin_RejectsMalformedConfiguredKey(t *testing.T) {
	t.Parallel()
	if err := bootstrapAdmin(t.Context(), &fakeAdminStore{}, "changeme", &bytes.Buffer{}, discard()); err == nil {
		t.Fatal("accepted a malformed ADMIN_BOOTSTRAP_KEY")
	}
}

func TestBootstrapAdmin_LosingARaceIsFine(t *testing.T) {
	t.Parallel()
	st := &fakeAdminStore{err: domain.ErrConflict}
	if err := bootstrapAdmin(t.Context(), st, "", &bytes.Buffer{}, discard()); err != nil {
		t.Fatalf("conflict should be tolerated: %v", err)
	}
}
