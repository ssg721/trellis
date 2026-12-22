package arm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
)

// Deployment is one resource to deploy. ARM remembers a deployment by its
// name, so whoever knows the name can ask how it went, even after a crash.
type Deployment struct {
	Name     string // at most 64 letters, digits, - _ and .
	Scope    Scope
	Type     Type
	Resource map[string]any // as in an ARM template, without type and apiVersion
}

// Deploy starts a deployment. It has only been accepted when this returns:
// Deployed says how it went.
func (c *Client) Deploy(ctx context.Context, d Deployment) error {
	template, err := d.template()
	if err != nil {
		return err
	}
	body := map[string]any{"properties": map[string]any{
		"mode":       "Incremental", // never touches other resources
		"template":   template,
		"parameters": d.parameters(),
	}}
	if d.Scope.ResourceGroup == "" {
		body["location"] = d.Scope.Location
	}
	_, err = c.do(ctx, http.MethodPut, deploymentID(d.Scope, d.Name), resourcesVersion, body, http.StatusOK, http.StatusCreated)
	return err
}

// Deployed reports whether a deployment has finished. One that failed is an
// error for which IsFailed is true.
func (c *Client) Deployed(ctx context.Context, in Scope, name string) (bool, error) {
	resp, err := c.do(ctx, http.MethodGet, deploymentID(in, name), resourcesVersion, nil, http.StatusOK)
	if err != nil {
		return false, err
	}
	var d struct {
		Properties struct {
			ProvisioningState string
			Error             json.RawMessage
		}
	}
	if err := decode(resp, &d); err != nil {
		return false, err
	}
	switch state := d.Properties.ProvisioningState; state {
	case "Succeeded":
		return true, nil
	case "Failed", "Canceled":
		return false, failed("Deployment"+state, d.Properties.Error)
	}
	return false, nil
}

func deploymentID(in Scope, name string) string {
	return in.ID() + "/providers/Microsoft.Resources/deployments/" + name
}

// Fields every template has as plain text. The rest may hold a secret.
var plain = []string{"name", "scope"}

// Fields that tell ARM how to deploy, not what the resource is.
var instructions = []string{"type", "apiVersion", "condition", "copy", "dependsOn", "resources", "comments"}

var fieldRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*$`)

// template is an ARM template with one resource. Every value is a parameter:
// ARM runs text in square brackets as code when it is in a template, but
// never when it is in a parameter.
func (d Deployment) template() (map[string]any, error) {
	resource := map[string]any{"type": d.Type.Name(), "apiVersion": d.Type.APIVersion}
	declared := map[string]any{"resource": map[string]any{"type": "secureObject"}} // not kept in ARM's history
	for field := range d.Resource {
		switch {
		case !fieldRE.MatchString(field) || slices.Contains(instructions, field):
			return nil, fmt.Errorf("%w: it can't have the field %q", ErrInvalid, field)
		case slices.Contains(plain, field):
			resource[field] = fmt.Sprintf("[parameters('%s')]", field)
			declared[field] = map[string]any{"type": "string"}
		default:
			resource[field] = fmt.Sprintf("[parameters('resource').%s]", field)
		}
	}
	schema := "https://schema.management.azure.com/schemas/2019-04-01/deploymentTemplate.json#"
	if d.Scope.ResourceGroup == "" {
		schema = "https://schema.management.azure.com/schemas/2018-05-01/subscriptionDeploymentTemplate.json#"
	}
	return map[string]any{
		"$schema": schema, "contentVersion": "1.0.0.0",
		"parameters": declared, "resources": []any{resource},
	}, nil
}

func (d Deployment) parameters() map[string]any {
	rest := map[string]any{}
	out := map[string]any{"resource": map[string]any{"value": rest}}
	for field, v := range d.Resource {
		if slices.Contains(plain, field) {
			out[field] = map[string]any{"value": v}
		} else {
			rest[field] = v
		}
	}
	return out
}
