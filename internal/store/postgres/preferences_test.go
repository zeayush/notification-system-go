package postgres_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/testutil/pgtest"
)

func TestGetPreferences_DefaultsWithoutOverrides(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	u := pgtest.InsertUser(t, db, pgtest.UserRow{})

	p, err := st.GetPreferences(t.Context(), u)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Values) != 4 {
		t.Fatalf("categories = %v; want 4", p.Values)
	}
	if p.Values["marketing"][domain.ChannelSMS] || !p.Values["marketing"][domain.ChannelEmail] {
		t.Errorf("marketing defaults = %v; want sms off, email on", p.Values["marketing"])
	}
	if !slices.Equal(p.Mandatory, []string{"security"}) {
		t.Errorf("mandatory = %v; want [security]", p.Mandatory)
	}
}

func TestSetPreferences_OverrideWins(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	ctx := t.Context()
	u := pgtest.InsertUser(t, db, pgtest.UserRow{})

	err := st.SetPreferences(ctx, u, domain.Preferences{
		"marketing":     {domain.ChannelSMS: true, domain.ChannelEmail: false},
		"transactional": {domain.ChannelPush: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.GetPreferences(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Values["marketing"][domain.ChannelSMS] || p.Values["marketing"][domain.ChannelEmail] ||
		p.Values["transactional"][domain.ChannelPush] {
		t.Fatalf("overrides not applied: %v", p.Values)
	}
	if !p.Values["reminders"][domain.ChannelEmail] {
		t.Fatal("an untouched category lost its default")
	}

	// Setting again updates in place.
	if err := st.SetPreferences(ctx, u, domain.Preferences{"marketing": {domain.ChannelSMS: false}}); err != nil {
		t.Fatal(err)
	}
	if p, _ = st.GetPreferences(ctx, u); p.Values["marketing"][domain.ChannelSMS] {
		t.Fatal("second update not applied")
	}
}

func TestSetPreferences_MandatoryCategoryIsRejected(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	u := pgtest.InsertUser(t, db, pgtest.UserRow{})
	err := st.SetPreferences(t.Context(), u, domain.Preferences{"security": {domain.ChannelSMS: false}})
	var ve *domain.ValidationError
	if !errors.As(err, &ve) || ve.Field != "security" {
		t.Fatalf("err = %v; want ValidationError on security", err)
	}
}

func TestSetPreferences_UnknownCategoryIsAValidationError(t *testing.T) {
	t.Parallel()
	st, db := newStore(t)
	u := pgtest.InsertUser(t, db, pgtest.UserRow{})
	err := st.SetPreferences(t.Context(), u, domain.Preferences{"newsletters": {domain.ChannelEmail: false}})
	var ve *domain.ValidationError
	if !errors.As(err, &ve) || ve.Field != "newsletters" {
		t.Fatalf("err = %v; want ValidationError on newsletters", err)
	}
}

func TestPreferences_UnknownUserIsNotFound(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t)
	ctx := t.Context()
	if _, err := st.GetPreferences(ctx, "nobody"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("get: err = %v; want ErrNotFound", err)
	}
	if err := st.SetPreferences(ctx, "nobody", domain.Preferences{"marketing": {domain.ChannelSMS: true}}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("set: err = %v; want ErrNotFound", err)
	}
	if err := st.SetPreferences(ctx, "nobody", domain.Preferences{}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("empty set: err = %v; want ErrNotFound", err)
	}
}
