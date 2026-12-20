// Package cloudcontrol makes AWS resources through Cloud Control, AWS's one
// API for most resource types. It has no code for any single type: what
// differs between them (where tags go, what identifies a resource, what can't
// change) is read from AWS's own schema of the type.
//
// Every resource it makes is tagged trellis:node_id, where the type has tags.
// One that exists without that tag is never taken over, changed or deleted.
package cloudcontrol

import (
	"context"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	sdk "github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/ssg721/trellis/provider"
)

// MoreOutputs adds what a template needs and AWS only gives inside another
// value: a template can't take a string apart.
type MoreOutputs func(properties map[string]any)

// Handler makes, changes, reads and deletes resources of any type Cloud
// Control supports.
type Handler struct {
	cloud   *sdk.Client
	types   *cloudformation.Client
	schemas *Schemas
	more    map[string]MoreOutputs // by type
}

// New returns a handler for one account and region. more is for the few types
// whose outputs need something added.
func New(cfg awssdk.Config, schemas *Schemas, more map[string]MoreOutputs) *Handler {
	return &Handler{cloud: sdk.NewFromConfig(cfg), types: cloudformation.NewFromConfig(cfg), schemas: schemas, more: more}
}

// resource pairs a request with what AWS says about its type.
func (h *Handler) resource(ctx context.Context, req provider.Request) (*resource, error) {
	typ, err := h.schemas.get(ctx, h.types, req.Type)
	if err != nil {
		return nil, err
	}
	return &resource{Request: req, cloud: h.cloud, typ: typ, more: h.more[req.Type]}, nil
}

// Create starts making a resource, or goes on with one started earlier.
func (h *Handler) Create(ctx context.Context, req provider.Request) (provider.Result, error) {
	r, err := h.resource(ctx, req)
	if err != nil {
		return provider.Result{}, err
	}
	return r.create(ctx)
}

// Update sends only what differs.
func (h *Handler) Update(ctx context.Context, req provider.Request) (provider.Result, error) {
	r, err := h.resource(ctx, req)
	if err != nil {
		return provider.Result{}, err
	}
	return r.update(ctx, req.ExternalID)
}

// Read returns every property as an output.
func (h *Handler) Read(ctx context.Context, req provider.Request) (provider.Result, error) {
	r, err := h.resource(ctx, req)
	if err != nil {
		return provider.Result{}, err
	}
	return r.read(ctx, req.ExternalID)
}

// Delete removes a resource.
func (h *Handler) Delete(ctx context.Context, req provider.Request) (provider.Result, error) {
	r, err := h.resource(ctx, req)
	if err != nil {
		return provider.Result{}, err
	}
	return r.delete(ctx, req.ExternalID)
}
