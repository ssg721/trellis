// Package route53 is what the provider does with Route 53's own API: it makes
// DNS records and finds hosted zones.
package route53

import (
	"context"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	sdk "github.com/aws/aws-sdk-go-v2/service/route53"

	"github.com/ssg721/trellis/provider"
)

// The resource types this package knows.
const (
	RecordSet  = "AWS::Route53::RecordSet"
	HostedZone = "AWS::Route53::HostedZone"
)

// Records makes, changes, reads and deletes DNS records.
//
// A DNS record has no tags, and Route 53 has no idempotency token. Its name
// does the work of both: a zone holds one record per name and type, so a
// repeated create can't make a second. A record that is there before the
// first try is somebody else's, and stops the create.
type Records struct {
	dns     *sdk.Client
	changes *changes
}

// NewRecords returns a handler for one account.
func NewRecords(cfg awssdk.Config) *Records {
	return &Records{dns: sdk.NewFromConfig(cfg), changes: newChanges()}
}

func (r *Records) record(req provider.Request) *record {
	return &record{Request: req, dns: r.dns, changes: r.changes}
}

// Create makes a record, if its name is free.
func (r *Records) Create(ctx context.Context, req provider.Request) (provider.Result, error) {
	return r.record(req).create(ctx)
}

// Update changes a record.
func (r *Records) Update(ctx context.Context, req provider.Request) (provider.Result, error) {
	return r.record(req).update(ctx, req.ExternalID)
}

// Read returns a record's settings.
func (r *Records) Read(ctx context.Context, req provider.Request) (provider.Result, error) {
	return r.record(req).read(ctx, req.ExternalID)
}

// Delete removes a record.
func (r *Records) Delete(ctx context.Context, req provider.Request) (provider.Result, error) {
	return r.record(req).delete(ctx, req.ExternalID)
}
