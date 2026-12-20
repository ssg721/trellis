package cloudcontrol

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
)

// resourceType is what the provider needs to know about an AWS resource
// type. It comes from AWS's schema of the type.
type resourceType struct {
	primary    []string        // the properties that identify a resource, e.g. BucketName
	createOnly map[string]bool // can't change once made
	writeOnly  map[string]bool // AWS never shows them again
	taggable   bool
	retaggable bool   // tags can change once made
	tagsIn     string // the property that holds tags, e.g. Tags
	tagsAsMap  bool   // {"k": "v"}, not [{"Key": "k", "Value": "v"}]
}

// Schemas reads each type's schema once. All accounts share it.
type Schemas struct {
	mu    sync.Mutex
	known map[string]*resourceType
}

// NewSchemas returns an empty cache.
func NewSchemas() *Schemas { return &Schemas{known: map[string]*resourceType{}} }

func (c *Schemas) get(ctx context.Context, cf *cloudformation.Client, name string) (*resourceType, error) {
	c.mu.Lock()
	t := c.known[name]
	c.mu.Unlock()
	if t != nil {
		return t, nil
	}
	out, err := cf.DescribeType(ctx, &cloudformation.DescribeTypeInput{Type: types.RegistryTypeResource, TypeName: &name})
	if err != nil {
		return nil, err
	}
	if t, err = parseType(awssdk.ToString(out.Schema)); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	c.mu.Lock()
	c.known[name] = t
	c.mu.Unlock()
	return t, nil
}

func parseType(schema string) (*resourceType, error) {
	var s struct {
		Primary    []string                   `json:"primaryIdentifier"`
		CreateOnly []string                   `json:"createOnlyProperties"`
		WriteOnly  []string                   `json:"writeOnlyProperties"`
		Properties map[string]json.RawMessage `json:"properties"`
		Defs       map[string]json.RawMessage `json:"definitions"`
		Tagging    struct {
			Taggable  bool    `json:"taggable"`
			Updatable *bool   `json:"tagUpdatable"`
			Property  *string `json:"tagProperty"`
		} `json:"tagging"`
	}
	if err := json.Unmarshal([]byte(schema), &s); err != nil {
		return nil, fmt.Errorf("read the type's schema: %w", err)
	}
	t := &resourceType{createOnly: map[string]bool{}, writeOnly: map[string]bool{}}
	for _, p := range s.Primary {
		t.primary = append(t.primary, strings.TrimPrefix(p, "/properties/"))
	}
	for _, p := range s.CreateOnly {
		t.createOnly[strings.TrimPrefix(p, "/properties/")] = true
	}
	for _, p := range s.WriteOnly {
		t.writeOnly[strings.TrimPrefix(p, "/properties/")] = true
	}

	t.tagsIn = "Tags"
	if s.Tagging.Property != nil {
		t.tagsIn = strings.TrimPrefix(*s.Tagging.Property, "/properties/")
	}
	raw, ok := s.Properties[t.tagsIn]
	if !s.Tagging.Taggable || !ok { // a few types keep tags somewhere unusual: not supported
		return t, nil
	}
	t.taggable, t.retaggable = true, s.Tagging.Updatable == nil || *s.Tagging.Updatable
	var shape struct {
		Ref  string `json:"$ref"`
		Type any    `json:"type"`
	}
	_ = json.Unmarshal(raw, &shape)
	if shape.Ref != "" {
		def := s.Defs[strings.TrimPrefix(shape.Ref, "#/definitions/")]
		_ = json.Unmarshal(def, &shape)
	}
	t.tagsAsMap = shape.Type != "array"
	return t, nil
}

// identifier is the id AWS will give a resource with these properties, or
// "" if AWS picks it.
func (t *resourceType) identifier(properties map[string]any) string {
	parts := make([]string, 0, len(t.primary))
	for _, p := range t.primary {
		v, ok := properties[p].(string)
		if !ok {
			return ""
		}
		parts = append(parts, v)
	}
	return strings.Join(parts, "|")
}
