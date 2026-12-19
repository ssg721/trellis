// trellis-provider-aws serves the AWS provider over HTTP, as its own program
// beside the reconciler. Point the reconciler at it with
// TRELLIS_PROVIDERS=aws=http://127.0.0.1:9100.
//
// Settings: TRELLIS_AWS_ROLE_ARN (aws.Options), httpapi.Serve's
// TRELLIS_PROVIDER_ADDR, and AWS's own, such as AWS_PROFILE.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/ssg721/trellis/provider/aws"
	"github.com/ssg721/trellis/provider/httpapi"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	p := aws.New(aws.Options{RoleARN: os.Getenv("TRELLIS_AWS_ROLE_ARN")}, log)
	if err := httpapi.Serve(ctx, p, log); err != nil {
		log.Error("trellis-provider-aws stopped", "err", err)
		os.Exit(1)
	}
}
