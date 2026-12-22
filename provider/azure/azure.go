// Package azure is the provider for Azure. Azure has one API for every
// resource, Azure Resource Manager (ARM), so this is one way of working for
// all types: nothing here is about a single service.
//
//	azure.go      the four calls of the contract
//	resource.go   one request on one resource
//	deletions.go  the deletes that are going on
//	tags.go       the tag that says a resource is ours
//	errors.go     what an error means for Trellis
//	arm/          the calls to ARM
package azure

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/azure/arm"
)

// Provider is the Azure provider.
type Provider struct {
	cloud     *arm.Client
	deletions deletions
	log       *slog.Logger
}

var _ provider.Provider = (*Provider)(nil)

// Options configure the provider. Credentials come from where every Azure
// tool looks for them: the environment, a managed identity, or az login.
type Options struct {
	// Endpoint is ARM's address, for a cloud other than the public one.
	Endpoint string
}

// New returns an Azure provider. It calls Azure only when it is asked to.
func New(opts Options, log *slog.Logger) (*Provider, error) {
	if opts.Endpoint == "" {
		opts.Endpoint = arm.PublicEndpoint
	}
	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return nil, err
	}
	cloud, err := arm.NewClient(opts.Endpoint, cred)
	if err != nil {
		return nil, err
	}
	return &Provider{cloud: cloud, log: log}, nil
}

// Apply creates or updates one resource.
func (p *Provider) Apply(ctx context.Context, req provider.Request) (provider.Result, error) {
	return p.run(req, func(r *resource) (provider.Result, error) { return r.apply(ctx) })
}

// Read returns what exists now.
func (p *Provider) Read(ctx context.Context, req provider.Request) (provider.Result, error) {
	if req.ExternalID == "" {
		return provider.Result{}, provider.ErrNotFound // nothing was ever made
	}
	return p.run(req, func(r *resource) (provider.Result, error) { return r.read(ctx) })
}

// Delete removes one resource.
func (p *Provider) Delete(ctx context.Context, req provider.Request) (provider.Result, error) {
	if req.ExternalID == "" {
		return provider.Result{}, nil // nothing was ever made
	}
	res, err := p.run(req, func(r *resource) (provider.Result, error) { return r.delete(ctx, &p.deletions) })
	if errors.Is(err, provider.ErrNotFound) {
		return provider.Result{}, nil // already gone
	}
	return res, err
}

// Lookup finds what already exists.
func (p *Provider) Lookup(ctx context.Context, req provider.Request) (provider.Result, error) {
	return p.run(req, func(r *resource) (provider.Result, error) { return r.lookup(ctx) })
}

// run does one call on one resource. Azure's own words can name the resource
// and its subscription, so they go to the log, not to users.
func (p *Provider) run(req provider.Request, call func(*resource) (provider.Result, error)) (provider.Result, error) {
	r, err := newResource(p.cloud, req)
	if err != nil {
		return provider.Result{}, p.explain(req, err)
	}
	res, err := call(r)
	return res, p.explain(req, err)
}

func (p *Provider) explain(req provider.Request, err error) error {
	if err == nil || errors.Is(err, provider.ErrNotFound) || errors.Is(err, context.Canceled) {
		return err
	}
	pe := classify(err)
	p.log.Warn("azure call failed", "node", req.NodeID, "type", req.Type, "operation", req.Operation, "code", pe.Code, "class", pe.Class, "err", err)
	return pe
}
