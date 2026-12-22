// Command migrate applies the schema migrations and bootstraps the first admin
// API client. It runs as a one-shot job (A14): compose starts api and worker
// only after it has completed, so replicas never race migrations and the API
// needs no DDL privileges.
//
//	migrate          apply migrations, bootstrap the admin (and demo) client,
//	                 seed templates
//	migrate keygen   print a fresh API key (for ADMIN_BOOTSTRAP_KEY or
//	                 DEMO_API_KEY)
//
// Re-running it is safe: applied migrations, existing clients and templates
// with a published version are skipped.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/stdlib"

	"github.com/zeayush/notification-system-go/internal/apikey"
	"github.com/zeayush/notification-system-go/internal/config"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/platform/pg"
	"github.com/zeayush/notification-system-go/internal/store/postgres"
	"github.com/zeayush/notification-system-go/internal/template"
	"github.com/zeayush/notification-system-go/internal/template/seed"
	"github.com/zeayush/notification-system-go/migrations"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "keygen" {
		raw, _ := apikey.Generate()
		fmt.Println(raw)
		return
	}
	os.Exit(run())
}

// run returns the exit code, so deferred cleanups run before os.Exit.
func run() int {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	log := logging.New(os.Stderr, cfg.LogFormat, cfg.LogLevel).With("service", "migrate")
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	pgCfg := cfg.PG.Pool("notify-migrate")
	pgCfg.StatementTimeout = 0 // DDL on a large table may legitimately take a while
	pool, err := pg.Open(ctx, pgCfg)
	if err != nil {
		log.Error("open postgres", logging.Err(err))
		return 1
	}
	defer pool.Close()

	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	version, err := migrations.Up(ctx, db)
	if err != nil {
		log.Error("migrate", logging.Err(err))
		return 1
	}
	log.Info("schema up to date", slog.Int64("version", version))

	st := postgres.New(pool, ids.V7{})
	if err := bootstrapAdmin(ctx, st, cfg.AdminBootstrapKey, os.Stdout, log); err != nil {
		log.Error("bootstrap admin client", logging.Err(err))
		return 1
	}
	if err := bootstrapDemo(ctx, st, cfg.Demo.APIKey, log); err != nil {
		log.Error("bootstrap demo client", logging.Err(err))
		return 1
	}

	if err := seedTemplates(ctx, st, log); err != nil {
		log.Error("seed templates", logging.Err(err))
		return 1
	}
	return 0
}

// seedTemplates installs the hotel's templates through the template admin, so
// they pass the same validation as an operator's (A21). Templates that already
// have a published version are left alone.
func seedTemplates(ctx context.Context, st *postgres.Store, log *slog.Logger) error {
	files, err := seed.Load(seed.HotelFS())
	if err != nil {
		return err
	}
	admin := template.NewAdmin(st, template.NewRenderer(st))
	published, err := seed.Apply(ctx, admin, files)
	if err != nil {
		return err
	}
	log.Info("templates seeded", slog.Int("published", len(published)), slog.Int("total", len(files)))
	return nil
}

// clientCreator is what bootstrapDemo needs from the store.
type clientCreator interface {
	CreateClient(ctx context.Context, name string, scopes []domain.Scope, keyHash [32]byte) (domain.Client, error)
}

// adminStore is what bootstrapAdmin needs from the store.
type adminStore interface {
	clientCreator
	HasAdminClient(ctx context.Context) (bool, error)
}

// bootstrapAdmin creates the "admin" client if no enabled admin exists. It uses
// configured if set; otherwise it generates a key and prints it once to out.
// The key is never logged.
func bootstrapAdmin(ctx context.Context, st adminStore, configured config.Secret, out io.Writer, log *slog.Logger) error {
	has, err := st.HasAdminClient(ctx)
	if err != nil {
		return err
	}
	if has {
		log.Info("admin client exists; nothing to bootstrap")
		return nil
	}

	raw := configured.Reveal()
	generated := raw == ""
	if generated {
		raw, _ = apikey.Generate()
	} else if !apikey.WellFormed(raw) {
		return errors.New("ADMIN_BOOTSTRAP_KEY is not a valid key; generate one with `migrate keygen`")
	}

	_, err = st.CreateClient(ctx, "admin", []domain.Scope{domain.ScopeSend, domain.ScopeAdmin}, apikey.Hash(raw))
	switch {
	case errors.Is(err, domain.ErrConflict):
		// A concurrent migrate run won, or a disabled client is named "admin".
		log.Warn("admin client already exists (possibly disabled); not creating another")
		return nil
	case err != nil:
		return err
	}

	if generated {
		fmt.Fprintf(out, "\nAdmin API key (shown once; store it now):\n\n  %s\n\n", raw)
	}
	log.Info("admin client created", slog.Bool("generated_key", generated))
	return nil
}

// bootstrapDemo creates the "demo" client, holding only the demo scope, from
// DEMO_API_KEY if it is set (PLAN §24.6). The key ships in the demo page, so
// it is never generated here: the operator chooses it, knowing it is public.
// To rotate it, disable the old client; a client named "demo" is not
// replaced.
func bootstrapDemo(ctx context.Context, st clientCreator, key config.Secret, log *slog.Logger) error {
	raw := key.Reveal()
	if raw == "" {
		return nil
	}
	if !apikey.WellFormed(raw) {
		return errors.New("DEMO_API_KEY is not a valid key; generate one with `migrate keygen`")
	}
	_, err := st.CreateClient(ctx, "demo", []domain.Scope{domain.ScopeDemo}, apikey.Hash(raw))
	switch {
	case errors.Is(err, domain.ErrConflict):
		log.Info("demo client exists; nothing to bootstrap")
		return nil
	case err != nil:
		return err
	}
	log.Info("demo client created")
	return nil
}
