// trellis-provider-azure serves the Azure provider over HTTP, as its own
// program beside the reconciler. Point the reconciler at it with
// TRELLIS_PROVIDERS=azure=http://127.0.0.1:9100.
//
// Settings: TRELLIS_AZURE_ENDPOINT (azure.Options), httpapi.Serve's
// TRELLIS_PROVIDER_ADDR, and Azure's own, such as AZURE_CLIENT_ID.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/ssg721/trellis/provider/azure"
	"github.com/ssg721/trellis/provider/httpapi"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log); err != nil {
		log.Error("trellis-provider-azure stopped", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger) error {
	p, err := azure.New(azure.Options{Endpoint: os.Getenv("TRELLIS_AZURE_ENDPOINT")}, log)
	if err != nil {
		return err
	}
	return httpapi.Serve(ctx, p, log)
}
