// Package arm talks to Azure Resource Manager (ARM), Azure's one API for
// every resource. It knows how ARM works, and nothing of Trellis: deploy one
// resource, read it, delete it.
package arm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	sdk "github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
)

// PublicEndpoint is ARM in the public cloud.
const PublicEndpoint = "https://management.azure.com"

// resourcesVersion is the API version of ARM's own types: deployments,
// resource groups and the list of types.
const resourcesVersion = "2021-04-01"

// Client calls ARM. One client serves every subscription its credential can
// reach.
type Client struct {
	endpoint string
	pipeline runtime.Pipeline
	taggable sync.Map // type name, in lower case, to bool
}

// credential marks its errors, so they can be told from ARM's.
type credential struct{ azcore.TokenCredential }

func (c credential) GetToken(ctx context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	token, err := c.TokenCredential.GetToken(ctx, opts)
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrCredentials, err)
	}
	return token, err
}

// NewClient returns a client for the ARM at endpoint. It never retries by
// itself, and never registers a resource provider: both are the caller's
// choice.
func NewClient(endpoint string, cred azcore.TokenCredential) (*Client, error) {
	endpoint = strings.TrimSuffix(endpoint, "/")
	opts := &sdk.ClientOptions{DisableRPRegistration: true}
	opts.Retry = policy.RetryOptions{MaxRetries: -1}
	opts.Telemetry.ApplicationID = "trellis"
	opts.Cloud = cloud.Configuration{Services: map[cloud.ServiceName]cloud.ServiceConfiguration{
		cloud.ResourceManager: {Endpoint: endpoint, Audience: endpoint},
	}}
	opts.InsecureAllowCredentialWithHTTP = strings.HasPrefix(endpoint, "http://127.0.0.1:") // a stand-in, on this machine
	c, err := sdk.NewClient("trellis", "v1.0.0", credential{cred}, opts)
	if err != nil {
		return nil, err
	}
	return &Client{endpoint: c.Endpoint(), pipeline: c.Pipeline()}, nil
}

// Get returns a resource as ARM shows it. Numbers stay as they were written.
func (c *Client) Get(ctx context.Context, id, apiVersion string) (map[string]any, error) {
	resp, err := c.do(ctx, http.MethodGet, id, apiVersion, nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	return out, decode(resp, &out)
}

// Taggable reports whether resources of a type can hold tags. ARM says so in
// its list of types; the answer never changes, so it is asked once.
func (c *Client) Taggable(ctx context.Context, subscription string, t Type) (bool, error) {
	if t.IsResourceGroup() {
		return true, nil
	}
	key := strings.ToLower(t.Name())
	if known, ok := c.taggable.Load(key); ok {
		return known.(bool), nil
	}
	resp, err := c.do(ctx, http.MethodGet, "/subscriptions/"+subscription+"/providers/"+t.Namespace, resourcesVersion, nil, http.StatusOK)
	if err != nil {
		return false, err
	}
	var namespace struct {
		ResourceTypes []struct{ ResourceType, Capabilities string }
	}
	if err := decode(resp, &namespace); err != nil {
		return false, err
	}
	taggable := false
	for _, rt := range namespace.ResourceTypes {
		if strings.EqualFold(rt.ResourceType, t.path()) {
			taggable = strings.Contains(rt.Capabilities, "SupportsTags")
		}
	}
	c.taggable.Store(key, taggable)
	return taggable, nil
}

// GroupIsEmpty reports whether a resource group has nothing in it.
func (c *Client) GroupIsEmpty(ctx context.Context, id string) (bool, error) {
	resp, err := c.do(ctx, http.MethodGet, id+"/resources", resourcesVersion, nil, http.StatusOK)
	if err != nil {
		return false, err
	}
	var list struct{ Value []json.RawMessage }
	err = decode(resp, &list)
	return len(list.Value) == 0, err
}

// do makes one call. Any status but the wanted ones is an *Error.
func (c *Client) do(ctx context.Context, method, id, apiVersion string, body any, want ...int) (*http.Response, error) {
	segments := strings.Split(id, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	req, err := runtime.NewRequest(ctx, method, runtime.JoinPaths(c.endpoint, strings.Join(segments, "/")))
	if err != nil {
		return nil, err
	}
	req.Raw().URL.RawQuery = url.Values{"api-version": {apiVersion}}.Encode()
	req.Raw().Header.Set("Accept", "application/json")
	if body != nil {
		if err := runtime.MarshalAsJSON(req, body); err != nil {
			return nil, err
		}
	}
	resp, err := c.pipeline.Do(req)
	if err != nil {
		return nil, err
	}
	if !runtime.HasStatusCode(resp, want...) {
		return nil, refused(runtime.NewResponseError(resp))
	}
	return resp, nil
}

func decode(resp *http.Response, into any) error {
	body, err := runtime.Payload(resp)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("read ARM's answer: %w", err)
	}
	return nil
}
