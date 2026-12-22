package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// Postgres error codes we branch on (https://www.postgresql.org/docs/17/errcodes-appendix.html).
const (
	codeUniqueViolation     = "23505"
	codeForeignKeyViolation = "23503"
	codeQueryCanceled       = "57014" // includes statement_timeout
	codeAdminShutdown       = "57P01"
	codeCrashShutdown       = "57P02"
	codeCannotConnectNow    = "57P03"
	codeTooManyConnections  = "53300"
	classConnection         = "08"
)

// mapErr converts a driver error into a domain error, keeping the original in
// the chain (multi-%w) so logs keep the Postgres detail while errors.Is sees the
// domain error. It is called once, at the method boundary. Errors that already
// carry a domain classification pass through unchanged, so a transaction never
// wraps the same error twice.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case isDomain(err):
		return err
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("%w: %w", domain.ErrNotFound, err)
	case errors.Is(err, context.Canceled):
		return err // the caller went away; nothing to classify
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: %w", domain.ErrUnavailable, err)
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case codeUniqueViolation:
			return fmt.Errorf("%w: %w", domain.ErrConflict, err)
		case codeForeignKeyViolation:
			return fmt.Errorf("%w: %s: %w", domain.ErrNotFound, pgErr.ConstraintName, err)
		case codeQueryCanceled, codeAdminShutdown, codeCrashShutdown, codeCannotConnectNow, codeTooManyConnections:
			return fmt.Errorf("%w: %w", domain.ErrUnavailable, err)
		}
		if strings.HasPrefix(pgErr.Code, classConnection) {
			return fmt.Errorf("%w: %w", domain.ErrUnavailable, err)
		}
		return err
	}

	var connErr *pgconn.ConnectError
	if errors.As(err, &connErr) {
		return fmt.Errorf("%w: %w", domain.ErrUnavailable, err)
	}
	return err
}

// fkViolation reports whether err is a foreign-key violation of constraint, for
// the few places where a missing referent is the caller's mistake (400) rather
// than a missing resource (404).
func fkViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == codeForeignKeyViolation && pgErr.ConstraintName == constraint
}

func isDomain(err error) bool {
	var (
		ve  *domain.ValidationError
		tde *domain.TemplateDataError
		ire *domain.InvalidRecipientError
	)
	return errors.Is(err, domain.ErrNotFound) ||
		errors.Is(err, domain.ErrTemplateNotFound) ||
		errors.Is(err, domain.ErrIdempotencyKeyReused) ||
		errors.Is(err, domain.ErrForbidden) ||
		errors.Is(err, domain.ErrConflict) ||
		errors.Is(err, domain.ErrUnavailable) ||
		errors.As(err, &ve) || errors.As(err, &tde) || errors.As(err, &ire)
}
