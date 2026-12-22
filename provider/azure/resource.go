package azure

import (
	"context"
	"errors"
	"maps"
	"strings"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/azure/arm"
)

// resource is one request on one resource. Its properties are the resource
// as an ARM template has it: name, location, sku, properties and so on.
type resource struct {
	provider.Request
	cloud *arm.Client
	typ   arm.Type
	place arm.Scope // where the request may work
}

func newResource(cloud *arm.Client, req provider.Request) (*resource, error) {
	typ, err := arm.ParseType(req.Type)
	if err != nil {
		return nil, err
	}
	place := arm.Scope{
		Subscription:  text(req.Target, "subscription"),
		ResourceGroup: text(req.Target, "resource_group"),
		Location:      text(req.Target, "location"),
	}
	if err := place.Check(); err != nil {
		return nil, errors.Join(errTarget, err)
	}
	return &resource{Request: req, cloud: cloud, typ: typ, place: place}, nil
}

// apply deploys the resource, or goes on with the deployment an earlier call
// started. The deployment is named after the token, so ARM itself remembers
// what was started: a repeat, even after a crash, finds it.
func (r *resource) apply(ctx context.Context) (provider.Result, error) {
	id, err := r.wantedID()
	if err != nil {
		return provider.Result{}, err
	}
	if r.ExternalID != "" && !strings.EqualFold(id, r.ExternalID) {
		return provider.Result{}, errReplace // another name is another resource
	}
	done, err := r.cloud.Deployed(ctx, r.deployedIn(), r.deployment())
	switch {
	case arm.IsGone(err):
		return r.deploy(ctx, id)
	case arm.IsFailed(err):
		return r.leftBehind(ctx, id, err)
	case err != nil && r.Repeat:
		return provider.Result{}, &unsettled{err} // an earlier call may have started it
	case err != nil:
		return provider.Result{}, err
	case !done:
		return provider.Result{InProgress: true}, nil
	}
	now, err := r.get(ctx, id)
	if errors.Is(err, provider.ErrNotFound) && r.ExternalID == "" {
		return provider.Result{}, errVanished
	}
	if err != nil {
		return provider.Result{}, err
	}
	return result(id, now), nil
}

// deploy starts a deployment, once it is sure that the resource is ours or
// doesn't exist.
func (r *resource) deploy(ctx context.Context, id string) (provider.Result, error) {
	taggable, err := r.cloud.Taggable(ctx, r.place.Subscription, r.typ)
	if err != nil {
		return provider.Result{}, err
	}
	now, err := r.get(ctx, id)
	missing := errors.Is(err, provider.ErrNotFound)
	switch {
	case missing && r.ExternalID == "":
	case err != nil:
		return provider.Result{}, err
	case r.ExternalID == "" && !(taggable && isOurs(now, r.NodeID)):
		return provider.Result{}, errAlreadyExists
	case taggable && !isOurs(now, r.NodeID):
		return provider.Result{}, errNotOurs
	}
	body := maps.Clone(r.Properties)
	if taggable {
		body["tags"] = r.tags(now)
	}
	err = r.cloud.Deploy(ctx, arm.Deployment{Name: r.deployment(), Scope: r.deployedIn(), Type: r.typ, Resource: body})
	var no *arm.Error
	if errors.As(err, &no) && no.Has("DeploymentActive", "DeploymentActiveAndUneditable") {
		err = nil // an earlier call was quicker
	}
	return provider.Result{InProgress: err == nil}, err
}

// leftBehind says why a deployment failed. If the resource exists all the
// same, its id is kept, so it is updated or deleted later, not forgotten.
func (r *resource) leftBehind(ctx context.Context, id string, cause error) (provider.Result, error) {
	if _, err := r.owned(ctx, id); err != nil {
		return provider.Result{}, cause
	}
	return provider.Result{ExternalID: id}, cause
}

func (r *resource) read(ctx context.Context) (provider.Result, error) {
	now, err := r.owned(ctx, r.ExternalID)
	if err != nil {
		return provider.Result{}, err
	}
	return result(r.ExternalID, now), nil
}

// delete starts deleting the resource, or asks how an earlier call's delete
// is going. If that is forgotten, by a crash, deleting again is safe.
func (r *resource) delete(ctx context.Context, open *deletions) (provider.Result, error) {
	d := open.take(r.Token)
	if d == nil {
		now, err := r.owned(ctx, r.ExternalID)
		if err != nil {
			return provider.Result{}, err
		}
		if state(now) == "Deleting" {
			return provider.Result{InProgress: true}, nil
		}
		if r.typ.IsResourceGroup() { // Azure would delete everything in it
			empty, err := r.cloud.GroupIsEmpty(ctx, r.ExternalID)
			if err != nil {
				return provider.Result{}, gone(err)
			}
			if !empty {
				return provider.Result{}, errGroupInUse
			}
		}
		if d, err = r.cloud.Delete(ctx, r.ExternalID, r.typ.APIVersion); err != nil {
			return provider.Result{}, gone(err)
		}
	}
	done, err := d.Done(ctx)
	if err != nil {
		return provider.Result{}, gone(err)
	}
	if !done {
		open.keep(r.Token, d)
	}
	return provider.Result{InProgress: !done}, nil
}

// lookup finds a resource by its name, in the target's resource group or in
// another one of the subscription.
func (r *resource) lookup(ctx context.Context) (provider.Result, error) {
	for field := range r.Properties {
		if field != "name" && field != "resourceGroup" {
			return provider.Result{}, errLookup
		}
	}
	in := r.place
	if group := text(r.Properties, "resourceGroup"); group != "" {
		in.ResourceGroup = group
	}
	if r.typ.IsResourceGroup() {
		in.ResourceGroup = ""
	}
	if err := in.Check(); err != nil {
		return provider.Result{}, errors.Join(errLookup, err)
	}
	id, err := r.typ.ID(in.ID(), text(r.Properties, "name"))
	if err != nil {
		return provider.Result{}, errors.Join(errLookup, err)
	}
	now, err := r.get(ctx, id)
	if errors.Is(err, provider.ErrNotFound) {
		return provider.Result{}, errNothingFound
	}
	if err != nil {
		return provider.Result{}, err
	}
	return result(id, now), nil
}

// wantedID is the id of the resource the properties describe. It must be
// inside the target: teams can be limited to some targets.
func (r *resource) wantedID() (string, error) {
	in := r.deployedIn().ID()
	if on := text(r.Properties, "scope"); on != "" {
		in = strings.TrimSuffix(on, "/")
	}
	id, err := r.typ.ID(in, text(r.Properties, "name"))
	if err != nil {
		return "", err
	}
	if !r.place.Contains(id) {
		return "", errOutside
	}
	return id, nil
}

// deployedIn is where the deployment goes: the target, except that a
// resource group is deployed in its subscription.
func (r *resource) deployedIn() arm.Scope {
	in := r.place
	if r.typ.IsResourceGroup() {
		in.ResourceGroup = ""
	}
	return in
}

func (r *resource) deployment() string { return "trellis-" + r.Token }

// get returns the resource as Azure shows it, whoever made it.
func (r *resource) get(ctx context.Context, id string) (map[string]any, error) {
	now, err := r.cloud.Get(ctx, id, r.typ.APIVersion)
	return now, gone(err)
}

// owned is get, for a resource Trellis made. It fails if the tag that says
// so is missing or names another node. A type that can't hold tags is
// trusted on its id, which Trellis only has after making it.
func (r *resource) owned(ctx context.Context, id string) (map[string]any, error) {
	taggable, err := r.cloud.Taggable(ctx, r.place.Subscription, r.typ)
	if err != nil {
		return nil, err
	}
	now, err := r.get(ctx, id)
	if err != nil {
		return nil, err
	}
	if taggable && !isOurs(now, r.NodeID) {
		return nil, errNotOurs
	}
	return now, nil
}

// result is what Trellis keeps: the resource as Azure shows it, with what is
// under properties at the top too, as a template can only name an output
// there. The state of its last change isn't a setting, so it is left out.
func result(id string, now map[string]any) provider.Result {
	outputs := maps.Clone(now)
	if inner, ok := now["properties"].(map[string]any); ok {
		inner = maps.Clone(inner)
		delete(inner, "provisioningState")
		outputs["properties"] = inner
		for k, v := range inner {
			if _, taken := outputs[k]; !taken {
				outputs[k] = v
			}
		}
	}
	return provider.Result{ExternalID: id, Outputs: outputs}
}

func state(now map[string]any) string {
	inner, _ := now["properties"].(map[string]any)
	return text(inner, "provisioningState")
}

func text(from map[string]any, key string) string {
	s, _ := from[key].(string)
	return s
}

// gone turns ARM's answer for a missing resource into the contract's.
func gone(err error) error {
	if arm.IsGone(err) {
		return provider.ErrNotFound
	}
	return err
}
