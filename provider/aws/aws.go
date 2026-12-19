// Package aws is the provider for AWS. It uses Cloud Control, AWS's one API
// for most resource types, so a new type needs no code here: what differs
// between types (where tags go, what identifies a resource, what can't
// change) is read from AWS's own schema of the type. A few types have a
// handler of their own (handlers).
//
// It only touches what is its own. Every resource it makes is tagged
// trellis:node_id, where the type has tags. One that exists without that tag
// is never taken over, changed or deleted: the call stops with a clear error.
package aws

import (
	"context"
	"errors"
	"log/slog"

	"github.com/ssg721/trellis/provider"
)

// Provider is the AWS provider.
type Provider struct {
	sessions *sessions
	types    *typeCache
	changes  *changes
	log      *slog.Logger
}

var _ provider.Provider = (*Provider)(nil)

// Options configure the provider. Credentials come from where every AWS tool
// looks for them: the environment, ~/.aws, or the machine's role.
type Options struct {
	// RoleARN is a role to assume in the account a resource belongs to, with
	// {account} for its number: arn:aws:iam::{account}:role/trellis. Empty
	// uses the credentials as they are, for one account only.
	RoleARN string
}

// New returns an AWS provider. It calls AWS only when it is asked to.
func New(opts Options, log *slog.Logger) *Provider {
	return &Provider{sessions: newSessions(opts), types: newTypeCache(), changes: newChanges(), log: log}
}

// handler does one request on one resource type.
type handler interface {
	create(ctx context.Context) (provider.Result, error)
	update(ctx context.Context, id string) (provider.Result, error)
	read(ctx context.Context, id string) (provider.Result, error)
	delete(ctx context.Context, id string) (provider.Result, error)
}

// handlers are the types that don't go through Cloud Control, because it
// doesn't cover them.
var handlers = map[string]func(*Provider, *session, provider.Request) handler{
	"AWS::Route53::RecordSet": newDNSRecord,
}

// handler returns what handles the request, signed in where it belongs.
func (p *Provider) handler(ctx context.Context, req provider.Request) (handler, error) {
	s, err := p.sessions.get(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	if custom, ok := handlers[req.Type]; ok {
		return custom(p, s, req), nil
	}
	typ, err := p.types.get(ctx, s.types, req.Type)
	if err != nil {
		return nil, err
	}
	return &cloudControl{Request: req, cloud: s.cloud, typ: typ}, nil
}

// explain turns any error into a classified one. AWS's own words can name
// the resource and its account, so they go to the log, not to users.
func (p *Provider) explain(req provider.Request, err error) error {
	if err == nil || errors.Is(err, provider.ErrNotFound) || errors.Is(err, context.Canceled) {
		return err
	}
	pe := classify(err)
	if req.Repeat && !certain(err, pe) {
		pe.Unsettled = true // this call failed, but an earlier one may still work out
	}
	p.log.Warn("aws call failed", "node", req.NodeID, "type", req.Type, "operation", req.Operation, "code", pe.Code, "class", pe.Class, "err", err)
	return pe
}

// Apply creates or updates one resource.
func (p *Provider) Apply(ctx context.Context, req provider.Request) (provider.Result, error) {
	h, err := p.handler(ctx, req)
	if err != nil {
		return provider.Result{}, p.explain(req, err)
	}
	var res provider.Result
	if req.ExternalID == "" {
		res, err = h.create(ctx)
	} else {
		res, err = h.update(ctx, req.ExternalID)
	}
	return res, p.explain(req, err)
}

// Read returns what exists now.
func (p *Provider) Read(ctx context.Context, req provider.Request) (provider.Result, error) {
	if req.ExternalID == "" {
		return provider.Result{}, provider.ErrNotFound // nothing was ever made
	}
	h, err := p.handler(ctx, req)
	if err != nil {
		return provider.Result{}, p.explain(req, err)
	}
	res, err := h.read(ctx, req.ExternalID)
	return res, p.explain(req, err)
}

// Delete removes one resource.
func (p *Provider) Delete(ctx context.Context, req provider.Request) (provider.Result, error) {
	if req.ExternalID == "" {
		return provider.Result{}, nil // nothing was ever made
	}
	h, err := p.handler(ctx, req)
	if err != nil {
		return provider.Result{}, p.explain(req, err)
	}
	res, err := h.delete(ctx, req.ExternalID)
	if errors.Is(err, provider.ErrNotFound) {
		return provider.Result{}, nil // already gone
	}
	return res, p.explain(req, err)
}
