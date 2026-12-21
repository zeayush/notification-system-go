package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zeayush/notification-system-go/internal/domain"
)

func TestMapErr(t *testing.T) {
	t.Parallel()
	pgErr := func(code string) error { return &pgconn.PgError{Code: code, ConstraintName: "c"} }
	other := errors.New("syntax error")

	tests := []struct {
		name string
		in   error
		want error // nil: returned unchanged
	}{
		{"no rows", pgx.ErrNoRows, domain.ErrNotFound},
		{"wrapped no rows", fmt.Errorf("scan: %w", pgx.ErrNoRows), domain.ErrNotFound},
		{"unique", pgErr("23505"), domain.ErrConflict},
		{"foreign key", pgErr("23503"), domain.ErrNotFound},
		{"statement timeout", pgErr("57014"), domain.ErrUnavailable},
		{"too many connections", pgErr("53300"), domain.ErrUnavailable},
		{"connection class", pgErr("08006"), domain.ErrUnavailable},
		{"deadline", context.DeadlineExceeded, domain.ErrUnavailable},
		{"other postgres error", pgErr("42601"), nil},
		{"unknown", other, nil},
	}
	for _, tt := range tests {
		got := mapErr(tt.in)
		if !errors.Is(got, tt.in) {
			t.Errorf("%s: mapErr lost the original error: %v", tt.name, got)
		}
		if tt.want != nil && !errors.Is(got, tt.want) {
			t.Errorf("%s: mapErr = %v; want %v", tt.name, got, tt.want)
		}
		if tt.want == nil && !errors.Is(got, tt.in) {
			t.Errorf("%s: mapErr changed an unclassified error: %v", tt.name, got)
		}
	}
}

func TestMapErr_DoesNotWrapTwice(t *testing.T) {
	t.Parallel()
	once := mapErr(pgx.ErrNoRows)
	if twice := mapErr(fmt.Errorf("tx: %w", once)); twice.Error() != "tx: "+once.Error() {
		t.Fatalf("mapErr re-wrapped a domain error: %q", twice)
	}
	if mapErr(nil) != nil {
		t.Fatal("mapErr(nil) != nil")
	}
	if !errors.Is(mapErr(context.Canceled), context.Canceled) || errors.Is(mapErr(context.Canceled), domain.ErrUnavailable) {
		t.Fatal("a cancelled caller is not an outage")
	}
}
