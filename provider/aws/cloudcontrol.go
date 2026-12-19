package aws

import (
	"context"
	"errors"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"

	"github.com/ssg721/trellis/provider"
)

// cloudControl handles every type that has no handler of its own.
type cloudControl struct {
	provider.Request
	cloud *cloudcontrol.Client
	typ   *resourceType
}

func (c *cloudControl) read(ctx context.Context, id string) (provider.Result, error) {
	now, err := c.owned(ctx, id)
	if err != nil {
		return provider.Result{}, err
	}
	return c.result(id, now), nil
}

func (c *cloudControl) create(ctx context.Context) (provider.Result, error) {
	state := c.typ.desired(c.Request)
	ev, err := c.ask(ctx, func() (*types.ProgressEvent, error) {
		out, err := c.cloud.CreateResource(ctx, &cloudcontrol.CreateResourceInput{
			TypeName: &c.Type, DesiredState: awssdk.String(encode(state)), ClientToken: &c.Token,
		})
		if err != nil {
			return nil, err
		}
		return out.ProgressEvent, nil
	})
	if err != nil {
		return c.leftBehind(ctx, state, err)
	}
	if ev == nil {
		return provider.Result{InProgress: true}, nil
	}
	id := awssdk.ToString(ev.Identifier)
	now, err := c.get(ctx, id)
	if errors.Is(err, provider.ErrNotFound) {
		return provider.Result{InProgress: true}, nil // made, but AWS doesn't show it everywhere yet
	}
	if err != nil {
		return provider.Result{ExternalID: id}, err
	}
	return c.result(id, now), nil
}

// leftBehind looks at what a failed create found or left. A resource with
// this node's tag is ours, from an earlier call: go on with it. Any other
// is someone else's, and stays untouched.
func (c *cloudControl) leftBehind(ctx context.Context, state map[string]any, cause error) (provider.Result, error) {
	var failed *failedError
	exists := errors.As(cause, &failed) && failed.code == string(types.HandlerErrorCodeAlreadyExists)
	id := ""
	if failed != nil {
		id = failed.id
	}
	if id == "" {
		id = c.typ.identifier(state)
	}
	if failed == nil || id == "" {
		return provider.Result{}, cause
	}
	now, err := c.get(ctx, id)
	switch {
	case err == nil && c.typ.taggable && c.typ.node(now) == c.NodeID.String():
		if !exists {
			return provider.Result{ExternalID: id}, cause // made, but not right: say why
		}
		res, err := c.update(ctx, id)
		if err != nil {
			res.ExternalID = id
		}
		return res, err
	case exists:
		return provider.Result{}, errAlreadyExists
	}
	return provider.Result{}, cause
}

func (c *cloudControl) update(ctx context.Context, id string) (provider.Result, error) {
	now, err := c.owned(ctx, id)
	if err != nil {
		return provider.Result{}, err
	}
	patch, err := c.typ.patch(c.Request, now)
	if err != nil {
		return provider.Result{}, err
	}
	if len(patch) == 0 {
		return c.result(id, now), nil
	}
	doc := encode(patch)
	ev, err := c.ask(ctx, func() (*types.ProgressEvent, error) {
		out, err := c.cloud.UpdateResource(ctx, &cloudcontrol.UpdateResourceInput{
			TypeName: &c.Type, Identifier: &id, PatchDocument: &doc,
			// AWS refuses a token it has seen with another patch. The patch
			// shrinks as AWS applies it, so it is part of the token.
			ClientToken: awssdk.String(hash(c.Token, doc)),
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
	if now, err = c.get(ctx, id); err != nil {
		return provider.Result{}, err
	}
	return c.result(id, now), nil
}

func (c *cloudControl) delete(ctx context.Context, id string) (provider.Result, error) {
	if _, err := c.owned(ctx, id); err != nil {
		return provider.Result{}, err
	}
	ev, err := c.ask(ctx, func() (*types.ProgressEvent, error) {
		out, err := c.cloud.DeleteResource(ctx, &cloudcontrol.DeleteResourceInput{
			TypeName: &c.Type, Identifier: &id, ClientToken: &c.Token,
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

// ask starts an operation, or finds the one an earlier call started: AWS
// answers a token it knows with the same operation. A nil event means it is
// still going on.
func (c *cloudControl) ask(ctx context.Context, start func() (*types.ProgressEvent, error)) (*types.ProgressEvent, error) {
	ev, err := start()
	var exists *types.AlreadyExistsException
	switch {
	case errors.As(err, &exists):
		return nil, &failedError{code: string(types.HandlerErrorCodeAlreadyExists), message: err.Error()}
	case err != nil:
		return nil, err
	}
	if !done(ev) {
		out, err := c.cloud.GetResourceRequestStatus(ctx, &cloudcontrol.GetResourceRequestStatusInput{RequestToken: ev.RequestToken})
		if err != nil {
			return nil, &startedError{err}
		}
		ev = out.ProgressEvent
	}
	switch {
	case !done(ev):
		return nil, nil
	case ev.OperationStatus == types.OperationStatusSuccess:
		return ev, nil
	case ev.ErrorCode == types.HandlerErrorCodeNotFound && c.Operation != provider.OpCreate:
		return nil, provider.ErrNotFound
	}
	return nil, &failedError{code: string(ev.ErrorCode), message: awssdk.ToString(ev.StatusMessage), id: awssdk.ToString(ev.Identifier)}
}

func done(ev *types.ProgressEvent) bool {
	switch ev.OperationStatus {
	case types.OperationStatusSuccess, types.OperationStatusFailed, types.OperationStatusCancelComplete:
		return true
	}
	return false
}

// get returns a resource's current properties.
func (c *cloudControl) get(ctx context.Context, id string) (map[string]any, error) {
	out, err := c.cloud.GetResource(ctx, &cloudcontrol.GetResourceInput{TypeName: &c.Type, Identifier: &id})
	var gone *types.ResourceNotFoundException
	if errors.As(err, &gone) {
		return nil, provider.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return decode(awssdk.ToString(out.ResourceDescription.Properties))
}

// owned is get, for a resource Trellis made. It fails if the tag that says
// so is missing or names another node. A type that can't hold tags is
// trusted on its id, which Trellis only has after making it.
func (c *cloudControl) owned(ctx context.Context, id string) (map[string]any, error) {
	now, err := c.get(ctx, id)
	if err != nil {
		return nil, err
	}
	if c.typ.taggable && c.typ.node(now) != c.NodeID.String() {
		return nil, errNotOurs
	}
	return now, nil
}

// result is what Trellis keeps: the id, and every property as an output.
func (c *cloudControl) result(id string, now map[string]any) provider.Result {
	if _, taken := now["Id"]; !taken {
		now["Id"] = id
	}
	if add, ok := moreOutputs[c.Type]; ok {
		add(now)
	}
	return provider.Result{ExternalID: id, Outputs: now}
}

// moreOutputs adds what a template needs and AWS only gives inside another
// value: a template can't take a string apart.
var moreOutputs = map[string]func(map[string]any){
	"AWS::EC2::VPCEndpoint": endpointName,
}

// endpointName adds DnsName and DnsHostedZoneId, the endpoint's name for the
// whole region, in the two parts an alias record needs. AWS lists it as
// "<zone id>:<name>" among names for one zone each, which are longer.
func endpointName(now map[string]any) {
	entries, _ := now["DnsEntries"].([]any)
	best := ""
	for _, e := range entries {
		zone, name, ok := strings.Cut(text(e), ":")
		if !ok || !strings.HasPrefix(name, "vpce-") || best != "" && len(name) >= len(best) {
			continue
		}
		best = name
		now["DnsName"], now["DnsHostedZoneId"] = name, zone
	}
}
