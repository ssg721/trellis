package arm

import (
	"context"
	"net/http"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
)

// Deletion is a delete that ARM has accepted.
type Deletion struct{ poller *runtime.Poller[any] }

// Delete starts deleting a resource.
func (c *Client) Delete(ctx context.Context, id, apiVersion string) (*Deletion, error) {
	resp, err := c.do(ctx, http.MethodDelete, id, apiVersion, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent)
	if err != nil {
		return nil, err
	}
	poller, err := runtime.NewPoller[any](resp, c.pipeline, nil)
	if err != nil {
		return nil, err
	}
	return &Deletion{poller}, nil
}

// Done asks ARM whether the resource is gone.
func (d *Deletion) Done(ctx context.Context) (bool, error) {
	if !d.poller.Done() {
		if _, err := d.poller.Poll(ctx); err != nil {
			return false, refused(err)
		}
	}
	if !d.poller.Done() {
		return false, nil
	}
	_, err := d.poller.Result(ctx)
	return err == nil, refused(err)
}
