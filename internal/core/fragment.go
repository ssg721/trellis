package core

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// FragmentSchema is the format of a fragment.
const FragmentSchema = "trellis/fragment@1"

// Fragment is a reusable, versioned piece of template owned by the platform
// team, such as org/placement@1. It can hold vars, resource defaults and a
// placement binding; never resources.
type Fragment struct {
	Schema           string                    `yaml:"schema"`
	Name             string                    `yaml:"name"`
	Version          int                       `yaml:"version"`
	Owners           []string                  `yaml:"owners"`
	Vars             map[string]map[string]any `yaml:"vars"`
	ResourceDefaults map[string]any            `yaml:"resource_defaults"`
	Placement        *Placement                `yaml:"placement"`
}

// Placement binds every role of a template to a resolver. The
// core passes the placement vars to the resolver unread: it never knows
// what they mean.
type Placement struct {
	// Resolver names the resolver, such as "org/placement-resolver@1".
	Resolver string `yaml:"resolver" json:"resolver"`
	// Vars are the vars that make up a placement, such as environment.
	Vars []string `yaml:"vars" json:"vars"`
	// Overrides names an optional var holding per-role overrides of those
	// vars: {"<role>": {"<var>": value}}.
	Overrides string `yaml:"overrides" json:"overrides,omitempty"`
}

var fragmentNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]*/[a-z][a-z0-9-]*$`)

// ParseFragment reads and checks one fragment.
func ParseFragment(src []byte) (*Fragment, []string) {
	var f Fragment
	dec := yaml.NewDecoder(bytes.NewReader(src))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, []string{"not a valid fragment: " + err.Error()}
	}
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if f.Schema != FragmentSchema {
		add("schema: must be %q, got %q", FragmentSchema, f.Schema)
	}
	if !fragmentNameRE.MatchString(f.Name) {
		add("name: %q must look like org/placement", f.Name)
	}
	if f.Version < 1 {
		add("version: must be 1 or more")
	}
	if len(f.Owners) == 0 {
		add("owners: at least one owner is required")
	}
	if p := f.Placement; p != nil {
		if p.Resolver == "" {
			add("placement.resolver: is required")
		}
		if len(p.Vars) == 0 {
			add("placement.vars: at least one var is required")
		}
		for _, v := range p.Vars {
			if _, ok := f.Vars[v]; !ok {
				add("placement.vars: %q is not one of the fragment's vars", v)
			}
		}
		if p.Overrides != "" {
			if o, ok := f.Vars[p.Overrides]; !ok {
				add("placement.overrides: %q is not one of the fragment's vars", p.Overrides)
			} else if o["type"] != "object" {
				add("placement.overrides: %q must be an object var", p.Overrides)
			}
		}
	}
	for k := range f.ResourceDefaults {
		if k != "tags" && k != "dimensions" && k != "properties" {
			add("resource_defaults: only tags, dimensions or properties, got %q", k)
		}
	}
	return &f, problems
}

// Key is the fragment's "name@version", as templates import it.
func (f *Fragment) Key() string { return f.Name + "@" + strconv.Itoa(f.Version) }

// imports parses every fragment a template imports, pinned by version.
func (c *checker) imports(imports []string, sources Fragments) []*Fragment {
	var out []*Fragment
	seen := map[string]bool{}
	for _, imp := range imports {
		name, ver, ok := strings.Cut(imp, "@")
		if !ok || !fragmentNameRE.MatchString(name) {
			c.addf("imports: %q must be a pinned fragment, such as org/placement@1", imp)
			continue
		}
		if _, err := strconv.Atoi(ver); err != nil {
			c.addf("imports: %q must pin a whole version number", imp)
			continue
		}
		if seen[imp] {
			c.addf("imports: %q is imported twice", imp)
			continue
		}
		seen[imp] = true
		src, ok := sources[imp]
		if !ok {
			c.addf("imports: no fragment %s", imp)
			continue
		}
		f, problems := ParseFragment(src)
		for _, p := range problems {
			c.addf("imports: %s: %s", imp, p)
		}
		if f == nil || len(problems) > 0 {
			continue
		}
		if f.Key() != imp {
			c.addf("imports: %s: the fragment says it is %s", imp, f.Key())
			continue
		}
		out = append(out, f)
	}
	return out
}

// inline merges imported fragments into one version: fragment vars
// join the contract (a name clash is an error); the template's resource
// defaults win over the fragment's; one fragment at most binds placement.
func (c *checker) inline(n int, v *Version, frags []*Fragment) {
	at := fmt.Sprintf("versions.%d", n)
	for _, f := range frags {
		if v.Vars == nil {
			v.Vars = map[string]map[string]any{}
		}
		for _, name := range sortedKeys(f.Vars) {
			if _, clash := v.Vars[name]; clash {
				c.addf("%s.vars.%s: also defined by %s; rename one", at, name, f.Key())
				continue
			}
			schema := map[string]any{}
			for k, val := range f.Vars[name] {
				schema[k] = val
			}
			v.Vars[name] = schema
		}
		if len(f.ResourceDefaults) > 0 {
			merged := map[string]any{}
			for _, part := range []string{"tags", "dimensions", "properties"} {
				m := map[string]any{}
				if fm, ok := f.ResourceDefaults[part].(map[string]any); ok {
					for k, val := range fm {
						m[k] = val
					}
				}
				if tm, ok := v.ResourceDefaults[part].(map[string]any); ok {
					for k, val := range tm { // the template wins
						m[k] = val
					}
				}
				if len(m) > 0 {
					merged[part] = m
				}
			}
			for k, val := range v.ResourceDefaults {
				if _, done := merged[k]; !done {
					merged[k] = val
				}
			}
			v.ResourceDefaults = merged
		}
		if f.Placement != nil {
			if v.Placement != nil {
				c.addf("%s: two imported fragments bind placement; import one", at)
				continue
			}
			p := *f.Placement
			v.Placement = &p
			// Overrides are keyed by this template's roles: only those.
			if p.Overrides != "" && len(v.Roles) > 0 {
				v.Vars[p.Overrides]["propertyNames"] = map[string]any{"enum": anySlice(sortedKeys(v.Roles))}
			}
		}
	}
}

func anySlice(s []string) []any {
	out := make([]any, len(s))
	for i, x := range s {
		out[i] = x
	}
	return out
}
