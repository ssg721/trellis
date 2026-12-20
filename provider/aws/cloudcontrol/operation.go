package cloudcontrol

import (
	"context"
	"errors"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	sdk "github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/internal/awserr"
)

// ask starts an operation, or finds the one an earlier call started: AWS
// answers a token it knows with the same operation. A nil event means it is
// still going on.
func (r *resource) ask(ctx context.Context, start func() (*types.ProgressEvent, error)) (*types.ProgressEvent, error) {
	ev, err := start()
	var exists *types.AlreadyExistsException
	switch {
	case errors.As(err, &exists):
		return nil, &awserr.Failed{Code: string(types.HandlerErrorCodeAlreadyExists), Message: err.Error()}
	case err != nil:
		return nil, err
	}
	if !done(ev) {
		out, err := r.cloud.GetResourceRequestStatus(ctx, &sdk.GetResourceRequestStatusInput{RequestToken: ev.RequestToken})
		if err != nil {
			return nil, &awserr.Started{Cause: err}
		}
		ev = out.ProgressEvent
	}
	switch {
	case !done(ev):
		return nil, nil
	case ev.OperationStatus == types.OperationStatusSuccess:
		return ev, nil
	case ev.ErrorCode == types.HandlerErrorCodeNotFound && r.Operation != provider.OpCreate:
		return nil, provider.ErrNotFound
	}
	return nil, &awserr.Failed{Code: string(ev.ErrorCode), Message: awssdk.ToString(ev.StatusMessage), ID: awssdk.ToString(ev.Identifier)}
}

func done(ev *types.ProgressEvent) bool {
	switch ev.OperationStatus {
	case types.OperationStatusSuccess, types.OperationStatusFailed, types.OperationStatusCancelComplete:
		return true
	}
	return false
}

// busy means another operation on the same resource is still going on:
// usually our own, from an earlier call.
func busy(err error) bool {
	var running *types.ConcurrentOperationException
	return errors.As(err, &running)
}
