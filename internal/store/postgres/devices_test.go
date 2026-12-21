package postgres_test

import (
	"errors"
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
)

func TestRegisterDevice_UnknownUserIsNotFound(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	_, err := st.RegisterDevice(t.Context(), domain.Device{UserID: "nobody", Platform: domain.PlatformAndroid, Token: "t"})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v; want ErrNotFound", err)
	}
}

func TestRegisterDevice_TokenMovesToTheNewUserAndIsReenabled(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	a := pgtest.InsertUser(t, db, pgtest.UserRow{})
	b := pgtest.InsertUser(t, db, pgtest.UserRow{})

	first, err := st.RegisterDevice(ctx, domain.Device{UserID: a, Platform: domain.PlatformAndroid, Token: "shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveDevice(ctx, a, "shared"); err != nil {
		t.Fatal(err)
	}
	moved, err := st.RegisterDevice(ctx, domain.Device{UserID: b, Platform: domain.PlatformWeb, Token: "shared"})
	if err != nil {
		t.Fatal(err)
	}
	if moved.ID != first.ID || moved.UserID != b || moved.Platform != domain.PlatformWeb {
		t.Fatalf("moved = %+v; want same ID, user %s, web", moved, b)
	}
	var disabled bool
	if err := db.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM devices WHERE token = 'shared'`).Scan(&disabled); err != nil {
		t.Fatal(err)
	}
	if disabled {
		t.Fatal("re-registered token is still disabled")
	}
}

func TestRemoveDevice_IsASoftDeleteAndIdempotent(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	u := pgtest.InsertUser(t, db, pgtest.UserRow{})
	if _, err := st.RegisterDevice(ctx, domain.Device{UserID: u, Platform: domain.PlatformIOS, Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := st.RemoveDevice(ctx, u, "tok"); err != nil {
			t.Fatal(err)
		}
	}
	var reason string
	if err := db.QueryRow(ctx, `SELECT disabled_reason FROM devices WHERE token = 'tok'`).Scan(&reason); err != nil {
		t.Fatalf("row gone (want a soft delete): %v", err)
	}
	if reason != "user_removed" {
		t.Fatalf("disabled_reason = %q", reason)
	}
}

func TestRemoveDevice_OtherUsersTokenIsNotFound(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	owner := pgtest.InsertUser(t, db, pgtest.UserRow{})
	intruder := pgtest.InsertUser(t, db, pgtest.UserRow{})
	if _, err := st.RegisterDevice(ctx, domain.Device{UserID: owner, Platform: domain.PlatformIOS, Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveDevice(ctx, intruder, "tok"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v; want ErrNotFound", err)
	}
}
