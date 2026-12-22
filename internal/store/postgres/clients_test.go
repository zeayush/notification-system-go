package postgres_test

import (
	"errors"
	"testing"

	"github.com/zeayush/notification-system-go/internal/apikey"
	"github.com/zeayush/notification-system-go/internal/domain"
)

func TestClients_CreateAndLookUpByKeyHash(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	ctx := t.Context()
	_, hash := apikey.Generate()

	created, err := st.CreateClient(ctx, "hotel", []domain.Scope{domain.ScopeSend}, hash)
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.ClientByKeyHash(ctx, hash)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != created.ID || got.Name != "hotel" || got.Disabled || !got.HasScope(domain.ScopeSend) || got.HasScope(domain.ScopeAdmin) {
		t.Fatalf("ClientByKeyHash = %+v", got)
	}

	_, unknown := apikey.Generate()
	if _, err := st.ClientByKeyHash(ctx, unknown); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown key err = %v; want ErrNotFound", err)
	}
}

func TestClients_DuplicateNameIsConflict(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	_, h1 := apikey.Generate()
	_, h2 := apikey.Generate()
	if _, err := st.CreateClient(t.Context(), "dup", []domain.Scope{domain.ScopeSend}, h1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateClient(t.Context(), "dup", []domain.Scope{domain.ScopeSend}, h2); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("err = %v; want ErrConflict", err)
	}
}

func TestClients_UnknownScopeIsRejectedByTheSchema(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	_, h := apikey.Generate()
	if _, err := st.CreateClient(t.Context(), "x", []domain.Scope{"root"}, h); err == nil {
		t.Fatal("CreateClient accepted an unknown scope")
	}
}

func TestClients_DemoScopeIsAccepted(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	_, h := apikey.Generate()
	c, err := st.CreateClient(t.Context(), "demo", []domain.Scope{domain.ScopeDemo}, h)
	if err != nil || !c.HasScope(domain.ScopeDemo) || c.HasScope(domain.ScopeSend) {
		t.Fatalf("demo client %+v, %v", c, err)
	}
}

func TestClients_HasAdminAndDisable(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	ctx := t.Context()

	if ok, err := st.HasAdminClient(ctx); err != nil || ok {
		t.Fatalf("empty db: HasAdminClient = %v, %v", ok, err)
	}
	_, h := apikey.Generate()
	admin, err := st.CreateClient(ctx, "admin", []domain.Scope{domain.ScopeSend, domain.ScopeAdmin}, h)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := st.HasAdminClient(ctx); !ok {
		t.Fatal("HasAdminClient = false after creating one")
	}

	if err := st.DisableClient(ctx, admin.ID); err != nil {
		t.Fatal(err)
	}
	if ok, _ := st.HasAdminClient(ctx); ok {
		t.Fatal("a disabled admin still counts")
	}
	got, err := st.ClientByKeyHash(ctx, h)
	if err != nil || !got.Disabled {
		t.Fatalf("disabled client lookup = %+v, %v; want Disabled", got, err)
	}
}
