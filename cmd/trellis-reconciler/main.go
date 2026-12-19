// Command trellis-reconciler makes the cloud match the graph.
//
// It polls Postgres (TRELLIS_DB_URL) every TRELLIS_POLL_INTERVAL (default 1s)
// for due nodes, calls their provider, and rolls results up to intents
// (internal/reconciler).
//
// TRELLIS_PROVIDERS names the providers that run as their own programs
// (provider/httpapi), such as "aws=http://127.0.0.1:9100". Without it, the
// fake provider runs inside this program and stands in for every cloud.
//
// TRELLIS_REFRESH_INTERVAL (default 5m) is how often a ready node is read
// again to notice changes made outside Trellis. TRELLIS_FAKE_CREATE_TAKES and
// TRELLIS_FAKE_STALL_AFTER_CREATE make the built-in fake slow, or stall as in
// a crash mid-call (provider/fake).
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ssg721/trellis/internal/reconciler"
	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/fake"
	"github.com/ssg721/trellis/provider/httpapi"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, every, refresh, err := setup(ctx)
	if err != nil {
		log.Error("trellis-reconciler can't start", "err", err)
		os.Exit(1)
	}
	defer pool.Close()
	providers, err := providers(ctx, pool)
	if err != nil {
		log.Error("trellis-reconciler can't start", "err", err)
		os.Exit(1)
	}
	log.Info("trellis-reconciler running", "poll", every, "providers", os.Getenv("TRELLIS_PROVIDERS"))
	rec := reconciler.New(pool, providers, log)
	if refresh >= 0 {
		rec.RefreshEvery = refresh
	}
	if err := rec.Run(ctx, every); err != nil {
		log.Error("trellis-reconciler stopped", "err", err)
		os.Exit(1)
	}
}

// providers returns each provider by the name templates use for it.
func providers(ctx context.Context, pool *pgxpool.Pool) (map[string]provider.Provider, error) {
	list := os.Getenv("TRELLIS_PROVIDERS")
	if list == "" {
		// Until the AWS provider exists, the fake
		// stands in for it.
		opts, err := fake.OptionsFromEnv()
		if err != nil {
			return nil, err
		}
		cloud, err := fake.New(ctx, pool, opts)
		if err != nil {
			return nil, err
		}
		return map[string]provider.Provider{"aws": cloud, "fake": cloud}, nil
	}
	out := map[string]provider.Provider{}
	for _, entry := range strings.Split(list, ",") {
		name, url, ok := strings.Cut(strings.TrimSpace(entry), "=")
		if !ok || name == "" || !strings.HasPrefix(url, "http") {
			return nil, fmt.Errorf("TRELLIS_PROVIDERS: %q isn't name=http://host:port", entry)
		}
		out[name] = httpapi.NewClient(url)
	}
	return out, nil
}

func setup(ctx context.Context) (*pgxpool.Pool, time.Duration, time.Duration, error) {
	every, refresh := time.Second, time.Duration(-1)
	for _, v := range []struct {
		env string
		dst *time.Duration
	}{{"TRELLIS_POLL_INTERVAL", &every}, {"TRELLIS_REFRESH_INTERVAL", &refresh}} {
		if s := os.Getenv(v.env); s != "" {
			d, err := time.ParseDuration(s)
			if err != nil {
				return nil, 0, 0, err
			}
			*v.dst = d
		}
	}
	pool, err := pgxpool.New(ctx, os.Getenv("TRELLIS_DB_URL"))
	if err != nil {
		return nil, 0, 0, err
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pctx); err != nil {
		pool.Close()
		return nil, 0, 0, err
	}
	return pool, every, refresh, nil
}
