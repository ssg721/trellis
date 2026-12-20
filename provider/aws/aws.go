// Package aws is the provider for AWS. It signs in where a resource belongs,
// picks what does the work, and classifies errors. The work itself is in one
// package per AWS service:
//
//	cloudcontrol   makes most types, through AWS's one API for them
//	route53        makes DNS records, finds hosted zones
//	ec2            finds subnets and security groups
//
// services.go says which type goes where.
package aws

import (
	"context"
	"errors"
	"log/slog"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/internal/awserr"
)

// Provider is the AWS provider.
type Provider struct {
	accounts   *accounts
	classifier *awserr.Classifier
	log        *slog.Logger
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
	return &Provider{accounts: newAccounts(opts), classifier: newClassifier(), log: log}
}

// handler returns what handles the request, signed in where it belongs.
func (p *Provider) handler(ctx context.Context, req provider.Request) (handler, error) {
	s, err := p.accounts.get(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return s.handler(req.Type), nil
}

// explain turns any error into a classified one. AWS's own words can name
// the resource and its account, so they go to the log, not to users.
func (p *Provider) explain(req provider.Request, err error) error {
	if err == nil || errors.Is(err, provider.ErrNotFound) || errors.Is(err, context.Canceled) {
		return err
	}
	pe := p.classifier.Classify(err)
	if req.Repeat && !awserr.Certain(err, pe) {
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
		res, err = h.Create(ctx, req)
	} else {
		res, err = h.Update(ctx, req)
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
	res, err := h.Read(ctx, req)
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
	res, err := h.Delete(ctx, req)
	if errors.Is(err, provider.ErrNotFound) {
		return provider.Result{}, nil // already gone
	}
	return res, p.explain(req, err)
}

// Lookup finds what already exists.
func (p *Provider) Lookup(ctx context.Context, req provider.Request) (provider.Result, error) {
	s, err := p.accounts.get(ctx, req.Target)
	if err != nil {
		return provider.Result{}, p.explain(req, err)
	}
	f, err := s.finder(req.Type)
	if err != nil {
		return provider.Result{}, p.explain(req, err)
	}
	res, err := f.Find(ctx, req)
	return res, p.explain(req, err)
}
