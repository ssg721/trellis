package cloudcontrol

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	sdk "github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/internal/awserr"
	"github.com/ssg721/trellis/provider/aws/internal/props"
)

// resource is one request on one resource, with what its type needs.
type resource struct {
	provider.Request
	cloud *sdk.Client
	typ   *resourceType
	more  MoreOutputs
}

func (r *resource) read(ctx context.Context, id string) (provider.Result, error) {
	now, err := r.owned(ctx, id)
	if err != nil {
		return provider.Result{}, err
	}
	return r.result(id, now), nil
}

func (r *resource) create(ctx context.Context) (provider.Result, error) {
	state := r.typ.desired(r.Request)
	ev, err := r.ask(ctx, func() (*types.ProgressEvent, error) {
		out, err := r.cloud.CreateResource(ctx, &sdk.CreateResourceInput{
			TypeName: &r.Type, DesiredState: awssdk.String(props.Encode(state)), ClientToken: &r.Token,
		})
		if err != nil {
			return nil, err
		}
		return out.ProgressEvent, nil
	})
	if err != nil {
		return r.leftBehind(ctx, state, err)
	}
	if ev == nil {
		return provider.Result{InProgress: true}, nil
	}
	id := awssdk.ToString(ev.Identifier)
	now, err := r.get(ctx, id)
	if errors.Is(err, provider.ErrNotFound) {
		return provider.Result{InProgress: true}, nil // made, but AWS doesn't show it everywhere yet
	}
	if err != nil {
		return provider.Result{ExternalID: id}, err
	}
	return r.result(id, now), nil
}

// leftBehind looks at what a failed create found or left. A resource with
// this node's tag is ours, from an earlier call: go on with it. Any other
// is someone else's, and stays untouched.
func (r *resource) leftBehind(ctx context.Context, state map[string]any, cause error) (provider.Result, error) {
	var failed *awserr.Failed
	exists := errors.As(cause, &failed) && failed.Code == string(types.HandlerErrorCodeAlreadyExists)
	id := ""
	if failed != nil {
		id = failed.ID
	}
	if id == "" {
		id = r.typ.identifier(state)
	}
	if failed == nil || id == "" {
		return provider.Result{}, cause
	}
	now, err := r.get(ctx, id)
	switch {
	case err == nil && r.typ.taggable && r.typ.node(now) == r.NodeID.String():
		if !exists {
			return provider.Result{ExternalID: id}, cause // made, but not right: say why
		}
		res, err := r.update(ctx, id)
		if err != nil {
			res.ExternalID = id
		}
		return res, err
	case exists:
		return provider.Result{}, awserr.ErrAlreadyExists
	}
	return provider.Result{}, cause
}

func (r *resource) update(ctx context.Context, id string) (provider.Result, error) {
	now, err := r.owned(ctx, id)
	if err != nil {
		return provider.Result{}, err
	}
	patch, err := r.typ.patch(r.Request, now)
	if err != nil {
		return provider.Result{}, err
	}
	if len(patch) == 0 {
		return r.result(id, now), nil
	}
	doc := props.Encode(patch)
	ev, err := r.ask(ctx, func() (*types.ProgressEvent, error) {
		out, err := r.cloud.UpdateResource(ctx, &sdk.UpdateResourceInput{
			TypeName: &r.Type, Identifier: &id, PatchDocument: &doc,
			// AWS refuses a token it has seen with another patch. The patch
			// shrinks as AWS applies it, so it is part of the token.
			ClientToken: awssdk.String(hash(r.Token, doc)),
		})
		if err != nil {
			return nil, err
		}
		return out.ProgressEvent, nil
	})
	if busy(err) || err == nil && ev == nil {
		return provider.Result{InProgress: true}, nil
	}
	if err != nil {
		return provider.Result{}, err
	}
	if now, err = r.get(ctx, id); err != nil {
		return provider.Result{}, err
	}
	return r.result(id, now), nil
}

func (r *resource) delete(ctx context.Context, id string) (provider.Result, error) {
	if _, err := r.owned(ctx, id); err != nil {
		return provider.Result{}, err
	}
	ev, err := r.ask(ctx, func() (*types.ProgressEvent, error) {
		out, err := r.cloud.DeleteResource(ctx, &sdk.DeleteResourceInput{
			TypeName: &r.Type, Identifier: &id, ClientToken: &r.Token,
		})
		if err != nil {
			return nil, err
		}
		return out.ProgressEvent, nil
	})
	if busy(err) {
		return provider.Result{InProgress: true}, nil
	}
	return provider.Result{InProgress: err == nil && ev == nil}, err
}

// get returns a resource's current properties.
func (r *resource) get(ctx context.Context, id string) (map[string]any, error) {
	out, err := r.cloud.GetResource(ctx, &sdk.GetResourceInput{TypeName: &r.Type, Identifier: &id})
	var gone *types.ResourceNotFoundException
	if errors.As(err, &gone) {
		return nil, provider.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return props.Decode(awssdk.ToString(out.ResourceDescription.Properties))
}

// owned is get, for a resource Trellis made. It fails if the tag that says
// so is missing or names another node. A type that can't hold tags is
// trusted on its id, which Trellis only has after making it.
func (r *resource) owned(ctx context.Context, id string) (map[string]any, error) {
	now, err := r.get(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.typ.taggable && r.typ.node(now) != r.NodeID.String() {
		return nil, errNotOurs
	}
	return now, nil
}

// result is what Trellis keeps: the id, and every property as an output.
func (r *resource) result(id string, now map[string]any) provider.Result {
	if _, taken := now["Id"]; !taken {
		now["Id"] = id
	}
	if r.more != nil {
		r.more(now)
	}
	return provider.Result{ExternalID: id, Outputs: now}
}

func hash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:16])
}
