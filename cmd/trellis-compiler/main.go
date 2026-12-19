// Command trellis-compiler turns intents into graph versions.
//
// It polls Postgres (TRELLIS_DB_URL) every TRELLIS_POLL_INTERVAL (default 1s)
// for intents whose generation is ahead of compiled_generation, and compiles
// each one (internal/compiler). Roles of templates that import
// org/placement@1 are placed with the mapping file TRELLIS_PLACEMENT_MAP;
// others get one static target. It stops cleanly on Ctrl-C or SIGTERM.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ssg721/trellis/internal/compiler"
	"github.com/ssg721/trellis/internal/compiler/intenttype/builtin"
	"github.com/ssg721/trellis/internal/compiler/resolver"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, every, err := setup(ctx)
	if err != nil {
		log.Error("trellis-compiler can't start", "err", err)
		os.Exit(1)
	}
	defer pool.Close()
	log.Info("trellis-compiler running", "poll", every)
	resolvers, err := resolver.FromEnv()
	if err != nil {
		log.Error("bad TRELLIS_PLACEMENT_MAP", "err", err)
		os.Exit(1)
	}
	if err := compiler.New(pool, resolvers, builtin.Compilers(), log).Run(ctx, every); err != nil {
		log.Error("trellis-compiler stopped", "err", err)
		os.Exit(1)
	}
}

func setup(ctx context.Context) (*pgxpool.Pool, time.Duration, error) {
	every := time.Second
	if s := os.Getenv("TRELLIS_POLL_INTERVAL"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			return nil, 0, err
		}
		every = d
	}
	pool, err := pgxpool.New(ctx, os.Getenv("TRELLIS_DB_URL"))
	if err != nil {
		return nil, 0, err
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pctx); err != nil {
		pool.Close()
		return nil, 0, err
	}
	return pool, every, nil
}
