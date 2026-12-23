module github.com/zeayush/notification-system-go

go 1.25.0

// Direct dependencies only; `go mod tidy` adds the indirect ones and go.sum.
// Each dependency arrives in the change that first needs it (IMPLEMENTATION_PLAN.md, go.mod).
require (
	github.com/emersion/go-smtp v0.21.3
	github.com/google/uuid v1.6.0
	github.com/jackc/pgx/v5 v5.7.5
	github.com/nyaruka/phonenumbers v1.4.0
	github.com/pressly/goose/v3 v3.24.1
	github.com/prometheus/client_golang v1.22.0
	github.com/redis/go-redis/v9 v9.7.3
	github.com/testcontainers/testcontainers-go v0.40.0
	github.com/testcontainers/testcontainers-go/modules/postgres v0.40.0
	github.com/testcontainers/testcontainers-go/modules/redis v0.40.0
	golang.org/x/net v0.43.0
	golang.org/x/oauth2 v0.30.0
	golang.org/x/sync v0.16.0
	golang.org/x/time v0.12.0
)

// The SDK is its own module (A15) so importers get only the standard library;
// test/e2e drives the service through it, from this directory.
require github.com/zeayush/notification-system-go/pkg/client v0.0.0

replace github.com/zeayush/notification-system-go/pkg/client => ./pkg/client
