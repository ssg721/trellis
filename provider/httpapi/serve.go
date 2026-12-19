package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/ssg721/trellis/provider"
)

// Serve runs p as its own program, until ctx is cancelled and the calls in
// flight have finished. It listens on TRELLIS_PROVIDER_ADDR. There is no
// login, so by default only this machine (or pod) reaches it.
func Serve(ctx context.Context, p provider.Provider, log *slog.Logger) error {
	addr := os.Getenv("TRELLIS_PROVIDER_ADDR")
	if addr == "" {
		addr = "127.0.0.1:9100"
	}
	srv := &http.Server{Addr: addr, Handler: Handler(p), ReadHeaderTimeout: 10 * time.Second}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	log.Info("serving", "addr", addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-finished
	return nil
}
