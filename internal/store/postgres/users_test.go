package postgres_test

import (
	"errors"
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
)

func TestUpsertUser_InsertsWithDefaults(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	u, err := st.UpsertUser(t.Context(), domain.User{ID: "guest_42", Name: "Asha", Email: "Asha@Example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if u.Email != "asha@example.com" {
		t.Errorf("email = %q; want lower-cased", u.Email)
	}
	if u.Locale != "en" || u.Timezone != "Asia/Kolkata" || u.Attrs == nil || u.CreatedAt.IsZero() {
		t.Errorf("defaults not applied: %+v", u)
	}
}

func TestUpsertUser_EmptyFieldsKeepStoredValues(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	ctx := t.Context()
	if _, err := st.UpsertUser(ctx, domain.User{
		ID: "guest_42", Name: "Asha", Email: "asha@example.com", PhoneE164: "+919812345678",
		Locale: "hi", Attrs: map[string]string{"city": "BLR"},
	}); err != nil {
		t.Fatal(err)
	}
	u, err := st.UpsertUser(ctx, domain.User{ID: "guest_42", Name: "Asha K"})
	if err != nil {
		t.Fatal(err)
	}
	if u.Name != "Asha K" || u.Email != "asha@example.com" || u.PhoneE164 != "+919812345678" ||
		u.Locale != "hi" || u.Attrs["city"] != "BLR" {
		t.Fatalf("partial update lost data: %+v", u)
	}
	if !u.UpdatedAt.After(u.CreatedAt) && !u.UpdatedAt.Equal(u.CreatedAt) {
		t.Fatalf("updated_at %v before created_at %v", u.UpdatedAt, u.CreatedAt)
	}
}

func TestGetUser_NotFound(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	if _, err := st.GetUser(t.Context(), "nobody"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v; want ErrNotFound", err)
	}
}

// A12: deleting a user scrubs the address snapshots but keeps the delivery rows.
func TestDeleteUser_ScrubsDeliveryAddressesAndKeepsHistory(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	id := pgtest.InsertUser(t, db, pgtest.UserRow{Email: "asha@example.com"})
	mine := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{UserID: id, Address: "asha@example.com", Status: "SENT"})
	other := pgtest.InsertDelivery(t, db, pgtest.DeliveryRow{UserID: "someone_else", Address: "x@example.com"})
	if _, err := st.RegisterDevice(ctx, domain.Device{UserID: id, Platform: domain.PlatformWeb, Token: "tok-1"}); err != nil {
		t.Fatal(err)
	}

	if err := st.DeleteUser(ctx, id); err != nil {
		t.Fatal(err)
	}

	if _, err := st.GetUser(ctx, id); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("user still there: %v", err)
	}
	var addr *string
	if err := db.QueryRow(ctx, `SELECT address FROM deliveries WHERE id = $1`, mine).Scan(&addr); err != nil {
		t.Fatalf("delivery row gone: %v", err)
	}
	if addr != nil {
		t.Fatalf("address not scrubbed: %q", *addr)
	}
	if err := db.QueryRow(ctx, `SELECT address FROM deliveries WHERE id = $1`, other).Scan(&addr); err != nil || addr == nil {
		t.Fatalf("another user's delivery was scrubbed: %v", err)
	}
	var devices int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM devices WHERE user_id = $1`, id).Scan(&devices); err != nil || devices != 0 {
		t.Fatalf("devices left: %d, %v", devices, err)
	}
}

func TestDeleteUser_MissingIsNotFound(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	if err := st.DeleteUser(t.Context(), "nobody"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v; want ErrNotFound", err)
	}
}
