// Command trellis-api serves the Trellis HTTP API: the routes in
// api/openapi.yaml, plus GET /healthz.
//
// It reads Postgres from TRELLIS_DB_URL, listens on TRELLIS_API_ADDR
// (default :8080) and shuts down cleanly on Ctrl-C or SIGTERM. A write is
// committed to the graph in the request, placed like the
// compiler does, with TRELLIS_PLACEMENT_MAP if set.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ssg721/trellis/internal/api"
	"github.com/ssg721/trellis/internal/compiler"
	"github.com/ssg721/trellis/internal/compiler/intenttype/builtin"
	"github.com/ssg721/trellis/internal/compiler/resolver"
	"github.com/ssg721/trellis/internal/ui"
)

// shutdownTimeout is how long requests in flight get to finish after a stop signal.
const shutdownTimeout = 10 * time.Second

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	addr := os.Getenv("TRELLIS_API_ADDR")
	if addr == "" {
		addr = ":8080"
	}

	dbURL := os.Getenv("TRELLIS_DB_URL")
	if dbURL == "" {
		logger.Error("TRELLIS_DB_URL is not set")
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		logger.Error("bad TRELLIS_DB_URL", "err", err)
		os.Exit(1)
	}
	defer pool.Close()
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = pool.Ping(pingCtx)
	cancel()
	if err != nil {
		logger.Error("can't reach Postgres", "err", err)
		os.Exit(1)
	}

	resolvers, err := resolver.FromEnv()
	if err != nil {
		logger.Error("bad TRELLIS_PLACEMENT_MAP", "err", err)
		os.Exit(1)
	}
	// The API commits each write to the graph, with the same
	// resolvers trellis-compiler uses.
	h, err := newHandler(api.NewServer(pool, compiler.New(pool, resolvers, builtin.Compilers(), logger), logger), logger)
	if err != nil {
		logger.Error("trellis-api can't start", "err", err)
		os.Exit(1)
	}
	if err := run(ctx, addr, h, logger); err != nil {
		logger.Error("trellis-api stopped", "err", err)
		os.Exit(1)
	}
}

// run serves h on addr until ctx is cancelled, then shuts down,
// giving requests in flight up to shutdownTimeout to finish.
func run(ctx context.Context, addr string, h http.Handler, logger *slog.Logger) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}

	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	logger.Info("trellis-api listening", "addr", ln.Addr().String())

	select {
	case err := <-served:
		return err // Serve only returns early on a real error.
	case <-ctx.Done():
	}

	logger.Info("trellis-api shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// newHandler builds the routes: /healthz, the web page under /ui/ (and /
// sends you there), then everything in the spec.
func newHandler(srv *api.Server, logger *slog.Logger) (http.Handler, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
	})
	mux.Handle("GET /ui/", ui.Handler())
	mux.Handle("GET /{$}", http.RedirectHandler("/ui/", http.StatusFound))
	return api.Register(mux, srv, logger)
}
