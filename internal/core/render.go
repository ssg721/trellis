package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// CompiledTemplate is one published version's template, as stored in
// intent_definitions.template. Numbers are json.Number.
type CompiledTemplate struct {
	Name             string                      `json:"name"`
	GraphType        string                      `json:"graph_type"`
	Version          int                         `json:"version"`
	Roles            map[string]string           `json:"roles"`
	Resources        map[string]CompiledResource `json:"resources"`
	Outputs          map[string]any              `json:"outputs"`
	ResourceDefaults map[string]any              `json:"resource_defaults"`
	Placement        *Placement                  `json:"placement"` // nil: one static target

	// Compiler names the Go compiler that makes the resources and output
	// expressions; empty for the default compiler. Until
	// Expand fills them in, a compiled version holds what its template
	// lists: resources and output expressions, or no resources and the
	// output schemas. Vars are its var names.
	Compiler string   `json:"compiler,omitempty"`
	Vars     []string `json:"vars,omitempty"`
}

// CompiledResource is one resource of a compiled template.
type CompiledResource struct {
	Type       string         `json:"type"`
	Role       string         `json:"role"`
	Lookup     map[string]any `json:"lookup"`
	Properties map[string]any `json:"properties"`
	Tags       map[string]any `json:"tags"`
	Dimensions map[string]any `json:"dimensions"`
	DependsOn  []string       `json:"depends_on"`
	Share      map[string]any `json:"share"`
}

// ParseCompiledTemplate reads intent_definitions.template.
func ParseCompiledTemplate(b []byte) (*CompiledTemplate, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var t CompiledTemplate
	if err := dec.Decode(&t); err != nil {
		return nil, fmt.Errorf("compiled template: %w", err)
	}
	return &t, nil
}

// RoleTarget is where one role's resources go: a provider and a concrete
// target, as a resolver returned it.
type RoleTarget struct {
	Provider        string         `json:"provider"`
	Target          map[string]any `json:"target"`
	ResolverVersion string         `json:"resolver_version,omitempty"`
}

// Resolved is the target per role, frozen on the intent (intents.resolved).
type Resolved map[string]RoleTarget

// A managed resource is made, changed and deleted by Trellis. A lookup
// already exists: Trellis only finds it and uses its outputs.
const (
	KindManaged = "managed"
	KindLookup  = "lookup"
)

// Rendered is one resource ready to compare with the graph.
type Rendered struct {
	Name       string
	Provider   string
	Type       string
	Kind       string // KindManaged or KindLookup
	Target     map[string]any
	Identity   map[string]any
	Properties map[string]any // for a lookup, what to look for
	Tags       map[string]any
	Dimensions map[string]any
	DependsOn  []string // other resources of the same intent
	Shared     bool     // the template marks it share: other intents may use the same node
	// Provenance: for each top-level property and tag, and for the share key,
	// the vars its value comes from. Errors name vars, never resources.
	Provenance map[string][]string
}

// Deferred values in rendered properties. Render
// writes a reference to another resource's output as {"$ref": "bucket.Arn"};
// plan.Diff binds it to the node, {"$ref": {"node": "<node_id>", "output": "Arn"}};
// the reconciler fills it at dispatch time. A string that mixes text and
// such references becomes {"$concat": ["text", {"$ref": …}, …]}.
const (
	RefKey    = "$ref"
	ConcatKey = "$concat"
)

// Render builds every resource of one intent from its template, its stored
// vars and its resolved targets, sorted by name. References to other
// resources stay deferred.
func Render(t *CompiledTemplate, intentID string, vars map[string]any, resolved Resolved) ([]Rendered, error) {
	out := make([]Rendered, 0, len(t.Resources))
	for _, name := range sortedKeys(t.Resources) {
		r, err := renderResource(t, name, intentID, vars, resolved)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// renderResource builds one resource, in value-layer order: the
// version's resource defaults, then the template's own values, both with
// vars filled in.
func renderResource(t *CompiledTemplate, name, intentID string, vars map[string]any, resolved Resolved) (Rendered, error) {
	r := t.Resources[name]
	role := r.Role
	if role == "" {
		role = DefaultRole
	}
	place, ok := resolved[role]
	if !ok {
		return Rendered{}, fmt.Errorf("resource %s: role %q has no resolved target", name, role)
	}
	out := Rendered{
		Name: name, Provider: place.Provider, Type: r.Type, Kind: KindManaged, Target: place.Target,
		Shared: r.Share != nil, Provenance: provenance(t, r),
	}
	propertyDefaults, tagDefaults := defaultsOf(t, "properties"), defaultsOf(t, "tags")
	if r.Lookup != nil {
		out.Kind = KindLookup
		r.Properties, r.Tags, propertyDefaults, tagDefaults = r.Lookup, nil, nil, nil
	}

	ctx := renderCtx{vars: vars, resolved: resolved, resources: t.Resources, deps: map[string]bool{}}
	for _, part := range []struct {
		name     string
		defaults map[string]any
		own      map[string]any
		to       *map[string]any
	}{
		{"properties", propertyDefaults, r.Properties, &out.Properties},
		{"tags", tagDefaults, r.Tags, &out.Tags},
		{"dimensions", defaultsOf(t, "dimensions"), r.Dimensions, &out.Dimensions},
	} {
		values, err := ctx.layer(name+"."+part.name, part.defaults, part.own)
		if err != nil {
			return Rendered{}, err
		}
		*part.to = values
	}
	// Effective template tags are queryable dimensions. Explicit dimensions win
	// on collisions, preserving the template author's existing dimension contract.
	if out.Kind == KindManaged {
		dimensions := make(map[string]any, len(out.Tags)+len(out.Dimensions))
		for key, value := range out.Tags {
			dimensions[key] = value
		}
		for key, value := range out.Dimensions {
			dimensions[key] = value
		}
		out.Dimensions = dimensions
	}
	for _, d := range r.DependsOn {
		ctx.deps[d] = true
	}

	var err error
	if out.Identity, err = ctx.identity(name, intentID, r.Share, place.Target); err != nil {
		return Rendered{}, err
	}
	out.DependsOn = sortedKeys(ctx.deps)
	return out, nil
}

func defaultsOf(t *CompiledTemplate, part string) map[string]any {
	m, _ := t.ResourceDefaults[part].(map[string]any)
	return m
}

// identity says which resource this is, so compiling again finds the same
// one instead of making another. It is private to the intent, unless the
// template shares it on a key. The target is always part of it: nothing is
// shared across environments.
func (c renderCtx) identity(name, intentID string, share, target map[string]any) (map[string]any, error) {
	key := map[string]any{"intent": intentID, "resource": name}
	if share != nil {
		shareKey, err := c.value(name+".share.key", share["key"])
		if err != nil {
			return nil, err
		}
		key = map[string]any{"share": shareKey}
	}
	return map[string]any{"key": key, "target": target}, nil
}

// ShareKeyProvenance is where Provenance lists the vars of the share key.
const ShareKeyProvenance = "share.key"

// provenance says which vars each top-level property and tag, and the share
// key, come from.
func provenance(t *CompiledTemplate, r CompiledResource) map[string][]string {
	out := map[string][]string{}
	if r.Share != nil {
		out[ShareKeyProvenance] = varsUsed(r.Share)
	}
	for part, own := range map[string]map[string]any{"properties": r.Properties, "tags": r.Tags} {
		for _, layer := range []map[string]any{defaultsOf(t, part), own} { // own last: it wins
			for field, v := range layer {
				out[part+"."+field] = varsUsed(v)
			}
		}
	}
	return out
}

type renderCtx struct {
	vars      map[string]any
	resolved  Resolved
	resources map[string]CompiledResource
	deps      map[string]bool
}

// layer merges base then over (later wins), rendering every value.
func (c renderCtx) layer(at string, base, over map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for _, m := range []map[string]any{base, over} {
		for k, v := range m {
			r, err := c.value(at+"."+k, v)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
	}
	return out, nil
}

func (c renderCtx) value(at string, v any) (any, error) {
	switch x := v.(type) {
	case string:
		return c.str(at, x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			r, err := c.value(at+"."+k, e)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			r, err := c.value(fmt.Sprintf("%s[%d]", at, i), e)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	default:
		return v, nil
	}
}

// str fills the references in one string. A string that is exactly one
// reference keeps the referenced value's type.
func (c renderCtx) str(at, s string) (any, error) {
	refs, exact, err := ParseRefs(s)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", at, err)
	}
	if len(refs) == 0 {
		return s, nil
	}
	if exact {
		return c.ref(at, refs[0])
	}
	// Interpolate. Text and var values join now; a resource output can't be
	// known until dispatch, so a string that uses one becomes a $concat.
	var parts []any
	text := ""
	deferred := false
	rest := s
	for _, r := range refs {
		i := strings.Index(rest, r.String())
		text += rest[:i]
		rest = rest[i+len(r.String()):]
		v, err := c.ref(at, r)
		if err != nil {
			return nil, err
		}
		if m, ok := v.(map[string]any); ok && m[RefKey] != nil {
			deferred = true
			if text != "" {
				parts = append(parts, text)
			}
			parts, text = append(parts, v), ""
			continue
		}
		text += textOf(v)
	}
	text += rest
	if !deferred {
		return text, nil
	}
	if text != "" {
		parts = append(parts, text)
	}
	return map[string]any{ConcatKey: parts}, nil
}

func (c renderCtx) ref(at string, r Ref) (any, error) {
	switch r.Namespace {
	case NSVars:
		v, ok := c.vars[r.Path[0]]
		if !ok {
			return nil, nil // an optional var the caller left out, with no default
		}
		return v, nil
	case NSResolved:
		rt, ok := c.resolved[r.Path[0]]
		if !ok {
			return nil, fmt.Errorf("%s: %s: role %q has no resolved target", at, r, r.Path[0])
		}
		v, ok := rt.Target[r.Path[1]]
		if !ok {
			return nil, fmt.Errorf("%s: %s: the %s target has no %q", at, r, r.Path[0], r.Path[1])
		}
		return v, nil
	default:
		if _, ok := c.resources[r.Namespace]; !ok {
			return nil, fmt.Errorf("%s: %s: unknown resource %q", at, r, r.Namespace)
		}
		c.deps[r.Namespace] = true
		return map[string]any{RefKey: r.Namespace + "." + strings.Join(r.Path, ".")}, nil
	}
}

func textOf(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	default:
		b, _ := EncodeJSON(x)
		return string(b)
	}
}

// RenderOutputs fills an intent's outputs from its resources' outputs.
// It fails if an output isn't available yet.
func RenderOutputs(outputs map[string]any, vars map[string]any, nodeOutputs map[string]map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for name, tmpl := range outputs {
		v, err := renderOutput(tmpl, vars, nodeOutputs)
		if err != nil {
			return nil, fmt.Errorf("output %s: %w", name, err)
		}
		out[name] = v
	}
	return out, nil
}

func renderOutput(v any, vars map[string]any, nodeOutputs map[string]map[string]any) (any, error) {
	switch x := v.(type) {
	case map[string]any: // an object output, such as each bucket's ARN by name
		out := make(map[string]any, len(x))
		for k, e := range x {
			r, err := renderOutput(e, vars, nodeOutputs)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			r, err := renderOutput(e, vars, nodeOutputs)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	}
	s, ok := v.(string)
	if !ok {
		return v, nil
	}
	refs, exact, err := ParseRefs(s)
	if err != nil || len(refs) == 0 {
		return s, err
	}
	get := func(r Ref) (any, error) {
		if r.Namespace == NSVars {
			return vars[r.Path[0]], nil
		}
		outs, ok := nodeOutputs[r.Namespace]
		if !ok {
			return nil, fmt.Errorf("%s: resource %q has no outputs yet", r, r.Namespace)
		}
		val, ok := outs[r.Path[0]]
		if !ok {
			return nil, fmt.Errorf("%s: resource %q has no output %q", r, r.Namespace, r.Path[0])
		}
		return val, nil
	}
	if exact {
		return get(refs[0])
	}
	for _, r := range refs {
		val, err := get(r)
		if err != nil {
			return nil, err
		}
		s = strings.Replace(s, r.String(), textOf(val), 1)
	}
	return s, nil
}

// varsUsed lists the vars a template value refers to.
func varsUsed(v any) []string {
	seen := map[string]bool{}
	WalkStrings(v, "", func(_, s string) {
		refs, _, _ := ParseRefs(s)
		for _, r := range refs {
			if r.Namespace == NSVars {
				seen[r.Path[0]] = true
			}
		}
	})
	return sortedKeys(seen)
}
