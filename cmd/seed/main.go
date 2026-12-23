// Command seed loads realistic users fast and reproducibly, for the 1M
// broadcast benchmark (PLAN §19 demo-broadcast).
//
//	seed [--users 1000000] [--seed 42] [--batch 50000] [--prefix seed_] [--truncate]
//	     [--email 0.85] [--phone 0.60] [--devices 0.30] [--dead 0.01]
//	     [--optout-email 0.10] [--optout-push 0.03] [--suppressed 0.01]
//	     [--optout-category marketing]
//
// The same --seed gives the same rows, so benchmark runs are comparable.
// Each batch is one transaction of four COPYs (users, devices,
// user_preferences, suppressions), streamed from the generator so memory
// stays flat whatever --users is. Afterwards VACUUM (ANALYZE) gives the
// planner real statistics and sets the visibility map, which is what makes
// the fan-out boundaries query an index-only scan.
//
// --truncate empties users (with their devices and preferences) and
// suppressions and restarts users.seq. Never run it while a broadcast is in
// flight: its chunks are seq ranges.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zeayush/notification-system-go/internal/config"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/platform/pg"
)

func main() { os.Exit(run()) }

func run() int {
	users := flag.Int("users", 1_000_000, "users to create")
	seed := flag.Uint64("seed", 42, "generator seed: the same seed gives the same rows")
	batch := flag.Int("batch", 50_000, "users per transaction")
	prefix := flag.String("prefix", "seed_", "user ID prefix")
	truncate := flag.Bool("truncate", false, "empty users and suppressions first (restarts users.seq)")
	m := defaultMix()
	flag.Float64Var(&m.Email, "email", m.Email, "share of users with an email")
	flag.Float64Var(&m.Phone, "phone", m.Phone, "share of users with a phone")
	flag.Float64Var(&m.Devices, "devices", m.Devices, "share of users with one or two devices")
	flag.Float64Var(&m.Dead, "dead", m.Dead, `share of device tokens starting "dead-"`)
	flag.Float64Var(&m.OptOutEmail, "optout-email", m.OptOutEmail, "share opted out of email for --optout-category")
	flag.Float64Var(&m.OptOutPush, "optout-push", m.OptOutPush, "share opted out of push for --optout-category")
	flag.Float64Var(&m.Suppressed, "suppressed", m.Suppressed, "share of emails on the suppression list")
	flag.StringVar(&m.OptOutCatKey, "optout-category", m.OptOutCatKey, "category the opt-outs apply to")
	flag.Parse()

	if err := m.validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *users < 1 || *users > 99_999_999 || *batch < 1 || *prefix == "" {
		fmt.Fprintln(os.Stderr, "--users must be 1–99999999, --batch positive and --prefix non-empty")
		return 2
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	log := logging.New(os.Stderr, cfg.LogFormat, cfg.LogLevel).With("service", "seed")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	pgCfg := cfg.PG.Pool("notify-seed")
	pgCfg.StatementTimeout = 0 // a 50k-row COPY and VACUUM may take a while
	pool, err := pg.Open(ctx, pgCfg)
	if err != nil {
		log.Error("open postgres", logging.Err(err))
		return 1
	}
	defer pool.Close()

	s := seeder{pool: pool, g: gen{seed: *seed, prefix: *prefix, mix: m}}
	if err := s.prepare(ctx, *truncate); err != nil {
		log.Error("prepare", logging.Err(err))
		return 1
	}

	start := time.Now()
	var total counts
	for from := 0; from < *users; from += *batch {
		to := min(from+*batch, *users)
		c, err := s.load(ctx, from, to)
		if err != nil {
			log.Error("load batch", slog.Int("from", from), slog.Int("to", to), logging.Err(err))
			return 1
		}
		total = total.add(c)
		log.Info("batch loaded", slog.Int("users", to),
			slog.Float64("users_per_sec", float64(to)/time.Since(start).Seconds()))
	}
	log.Info("loaded", slog.Int64("users", total.users), slog.Int64("devices", total.devices),
		slog.Int64("opt_outs", total.prefs), slog.Int64("suppressions", total.suppressions),
		slog.Duration("took", time.Since(start).Round(time.Millisecond)))

	vstart := time.Now()
	if _, err := pool.Exec(ctx, "VACUUM (ANALYZE) users, devices, user_preferences, suppressions"); err != nil {
		log.Error("vacuum", logging.Err(err))
		return 1
	}
	log.Info("vacuumed and analysed", slog.Duration("took", time.Since(vstart).Round(time.Millisecond)))
	return 0
}

type seeder struct {
	pool *pgxpool.Pool
	g    gen
}

type counts struct{ users, devices, prefs, suppressions int64 }

func (c counts) add(o counts) counts {
	return counts{c.users + o.users, c.devices + o.devices, c.prefs + o.prefs, c.suppressions + o.suppressions}
}

// prepare truncates, or refuses to run over an earlier seed with the same
// prefix: COPY would fail on the first duplicate key anyway, after a long
// wait.
func (s seeder) prepare(ctx context.Context, truncate bool) error {
	if truncate {
		if _, err := s.pool.Exec(ctx, "TRUNCATE users, suppressions RESTART IDENTITY CASCADE"); err != nil {
			return fmt.Errorf("truncate: %w", err)
		}
		return nil
	}
	var exists bool
	if err := s.pool.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM users WHERE starts_with(id, $1))", s.g.prefix).Scan(&exists); err != nil {
		return fmt.Errorf("check existing: %w", err)
	}
	if exists {
		return fmt.Errorf("users with prefix %q exist: pass --truncate or another --prefix", s.g.prefix)
	}
	return nil
}

// load copies users [from, to) and their rows in one transaction, so a
// failed batch leaves nothing half-written. users.seq is an identity column:
// it is omitted and Postgres numbers the rows in COPY order.
func (s seeder) load(ctx context.Context, from, to int) (counts, error) {
	var c counts
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		cat := s.g.mix.OptOutCatKey
		steps := []struct {
			table string
			cols  []string
			rows  func(p profile) [][]any
			n     *int64
		}{
			{"users", []string{"id", "name", "email", "phone_e164", "attrs"}, func(p profile) [][]any {
				return [][]any{{p.ID, p.Name, nullable(p.Email), nullable(p.Phone), p.Attrs}}
			}, &c.users},
			{"devices", []string{"id", "user_id", "platform", "token"}, func(p profile) [][]any {
				out := make([][]any, 0, len(p.Devices))
				for _, d := range p.Devices {
					out = append(out, []any{d.ID, p.ID, d.Platform, d.Token})
				}
				return out
			}, &c.devices},
			{"user_preferences", []string{"user_id", "category", "channel", "enabled"}, func(p profile) [][]any {
				var out [][]any
				if p.OptOutEmail {
					out = append(out, []any{p.ID, cat, "email", false})
				}
				if p.OptOutPush {
					out = append(out, []any{p.ID, cat, "push", false})
				}
				return out
			}, &c.prefs},
			{"suppressions", []string{"channel", "address", "reason"}, func(p profile) [][]any {
				if !p.Suppressed {
					return nil
				}
				return [][]any{{"email", p.Email, "unsubscribed"}}
			}, &c.suppressions},
		}
		for _, st := range steps {
			n, err := tx.CopyFrom(ctx, pgx.Identifier{st.table}, st.cols, s.source(from, to, st.rows))
			if err != nil {
				return fmt.Errorf("copy %s: %w", st.table, err)
			}
			*st.n = n
		}
		return nil
	})
	if err != nil {
		return counts{}, fmt.Errorf("users %d–%d: %w", from, to, err)
	}
	return c, nil
}

// source streams the rows that rows derives from users [from, to),
// generating one profile at a time.
func (s seeder) source(from, to int, rows func(profile) [][]any) pgx.CopyFromSource {
	i := from
	var buf [][]any
	return pgx.CopyFromFunc(func() ([]any, error) {
		for len(buf) == 0 {
			if i >= to {
				return nil, nil // end of data
			}
			buf = rows(s.g.profile(i))
			i++
		}
		row := buf[0]
		buf = buf[1:]
		return row, nil
	})
}

// nullable maps "" to NULL.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
