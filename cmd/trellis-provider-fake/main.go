// trellis-provider-fake serves the fake provider over HTTP, as its own
// program beside the reconciler. Point the reconciler at it with
// TRELLIS_PROVIDERS=aws=http://127.0.0.1:9100.
//
// Settings: TRELLIS_FAKE_DB_URL (the Postgres it keeps its cloud in),
// fake.OptionsFromEnv, and httpapi.Serve's TRELLIS_PROVIDER_ADDR.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ssg721/trellis/provider/fake"
	"github.com/ssg721/trellis/provider/httpapi"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log); err != nil {
		log.Error("trellis-provider-fake stopped", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger) error {
	url := os.Getenv("TRELLIS_FAKE_DB_URL")
	if url == "" {
		return errors.New("TRELLIS_FAKE_DB_URL is not set")
	}
	opts, err := fake.OptionsFromEnv()
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	p, err := fake.New(ctx, pool, opts)
	if err != nil {
		return err
	}

	return httpapi.Serve(ctx, p, log)
}
