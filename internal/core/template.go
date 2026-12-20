package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// TemplateSchema is the only template format the core reads.
const TemplateSchema = "trellis/template@1"

// Template is an intent type as its owners write it.
type Template struct {
	Schema    string           `yaml:"schema" json:"schema,omitempty"`
	Name      string           `yaml:"name" json:"name,omitempty"`
	Owners    []string         `yaml:"owners" json:"owners,omitempty"`
	GraphType string           `yaml:"graph_type" json:"graph_type,omitempty"`
	Imports   []string         `yaml:"imports" json:"imports,omitempty"`
	Versions  map[int]*Version `yaml:"versions" json:"versions,omitempty"`
}

// Version is one version of a template.
type Version struct {
	IdempotencyKeys  []string                  `yaml:"idempotency_keys" json:"idempotency_keys,omitempty"`
	Status           string                    `yaml:"status" json:"status,omitempty"`
	Roles            map[string]string         `yaml:"roles" json:"roles,omitempty"`
	Vars             map[string]map[string]any `yaml:"vars" json:"vars,omitempty"`
	ResourceDefaults map[string]any            `yaml:"resource_defaults" json:"resource_defaults,omitempty"`
	Resources        map[string]*Resource      `yaml:"resources" json:"resources,omitempty"`
	Outputs          map[string]any            `yaml:"outputs" json:"outputs,omitempty"`
	Migrations       []Migration               `yaml:"migrations" json:"migrations,omitempty"`

	// Compiler names the Go compiler of this version, such as
	// "s3-buckets@1". A version with a compiler may list
	// resources and output expressions for it to start from; one that lists
	// none declares its outputs as JSON Schemas, which the compiler fills.
	Compiler string `yaml:"compiler" json:"compiler,omitempty"`

	// Placement comes from an imported fragment, never from the template
	// itself.
	Placement *Placement `yaml:"-" json:"placement,omitempty"`
}

// Resource is one resource of a version.
type Resource struct {
	Type         string              `yaml:"type" json:"type,omitempty"`
	Role         string              `yaml:"role" json:"role,omitempty"`
	Lookup       map[string]any      `yaml:"lookup" json:"lookup,omitempty"`
	Properties   map[string]any      `yaml:"properties" json:"properties,omitempty"`
	Configurable map[string][]string `yaml:"configurable" json:"configurable,omitempty"`
	Locked       []string            `yaml:"locked" json:"locked,omitempty"`
	Share        map[string]any      `yaml:"share" json:"share,omitempty"`
	Stateful     bool                `yaml:"stateful" json:"stateful,omitempty"`
	DependsOn    []string            `yaml:"depends_on" json:"depends_on,omitempty"`
	Tags         map[string]any      `yaml:"tags" json:"tags,omitempty"`
	Dimensions   map[string]any      `yaml:"dimensions" json:"dimensions,omitempty"`
}

// Migration says how to move from an earlier version.
type Migration struct {
	From   int               `yaml:"from" json:"from,omitempty"`
	Rename map[string]string `yaml:"rename" json:"rename,omitempty"`
}

// Var attributes Trellis reads; every other key is JSON Schema.
var trellisVarKeys = map[string]bool{
	"required": true, "immutable": true, "secret": true, "dimension": true, "lookup": true,
}

var (
	nameRE   = regexp.MustCompile(`^[a-z]([a-z0-9-]*[a-z0-9])?$`) // DNS label, as in the API spec
	varRE    = regexp.MustCompile(`^[a-z][A-Za-z0-9_]*$`)         // input names may use camelCase
	identRE  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)            // var, role and resource names
	statuses = map[string]int{"active": 1, "deprecated": 2, "retired": 3}
	// compilerRE is a compiler's name and version, such as s3-buckets@1.
	compilerRE = regexp.MustCompile(`^[a-z][a-z0-9-]*@[1-9][0-9]*$`)
)

// DefaultRole is the role of a resource that names none.
const DefaultRole = "default"

// Published is one version ready to store in intent_definitions.
type Published struct {
	Name        string
	Version     int32
	Status      string
	Contract    []byte // {"vars": <JSON Schema>, "outputs": <JSON Schema>}
	Template    []byte // the compiled version: everything but its status
	ContentHash string // SHA-256, hex, of the contract and the template together
}

// TemplateError lists every problem found in a template.
type TemplateError struct {
	File     string
	Problems []string
}

func (e *TemplateError) Error() string {
	return fmt.Sprintf("%s: %d problem(s):\n  - %s", e.File, len(e.Problems), strings.Join(e.Problems, "\n  - "))
}

// Fragments holds fragment sources by "name@version", such as
// "org/placement@1": the fragments a template may import.
type Fragments map[string][]byte

// LoadTemplate parses and checks a template, inlines the fragments it
// imports, and compiles every version. It reports every problem it finds,
// not just the first.
func LoadTemplate(file string, src []byte, fragments Fragments) (*Template, []Published, error) {
	var t Template
	dec := yaml.NewDecoder(bytes.NewReader(src))
	dec.KnownFields(true)
	if err := dec.Decode(&t); err != nil {
		return nil, nil, &TemplateError{File: file, Problems: []string{"not a valid template: " + err.Error()}}
	}
	c := &checker{}
	c.checkTop(&t)
	frags := c.imports(t.Imports, fragments)
	var out []Published
	for _, n := range sortedInts(t.Versions) {
		v := t.Versions[n]
		if v == nil {
			c.addf("versions.%d: is empty", n)
			continue
		}
		c.inline(n, v, frags)
		if p, ok := c.checkVersion(&t, n, v); ok {
			out = append(out, p)
		}
	}
	if len(c.problems) > 0 {
		return nil, nil, &TemplateError{File: file, Problems: c.problems}
	}
	return &t, out, nil
}

type checker struct{ problems []string }

func (c *checker) addf(format string, args ...any) {
	c.problems = append(c.problems, fmt.Sprintf(format, args...))
}

func (c *checker) checkTop(t *Template) {
	if t.Schema != TemplateSchema {
		c.addf("schema: must be %q, got %q", TemplateSchema, t.Schema)
	}
	if !nameRE.MatchString(t.Name) || len(t.Name) > 63 {
		c.addf("name: %q must be lowercase letters, digits and '-', at most 63 characters", t.Name)
	}
	if len(t.Owners) == 0 {
		c.addf("owners: at least one owner is required")
	}
	if t.GraphType == "" {
		c.addf("graph_type: is required")
	}
	if len(t.Versions) == 0 {
		c.addf("versions: at least one version is required")
		return
	}
	ns := sortedInts(t.Versions)
	if ns[0] < 1 {
		c.addf("versions: version numbers start at 1, got %d", ns[0])
	}
	if latest := t.Versions[ns[len(ns)-1]]; latest != nil && latest.Status != "active" {
		c.addf("versions.%d: the latest version must be active, got %q", ns[len(ns)-1], latest.Status)
	}
}

func (c *checker) checkVersion(t *Template, n int, v *Version) (Published, bool) {
	at := fmt.Sprintf("versions.%d", n)
	before := len(c.problems)

	if _, ok := statuses[v.Status]; !ok {
		c.addf("%s.status: must be active, deprecated or retired, got %q", at, v.Status)
	}

	// Roles: each has one provider.
	if len(v.Roles) == 0 {
		c.addf("%s.roles: at least one role is required, such as {default: fake}", at)
	}
	for _, r := range sortedKeys(v.Roles) {
		if !identRE.MatchString(r) {
			c.addf("%s.roles.%s: role names are lowercase letters, digits and '_'", at, r)
		}
		if v.Roles[r] == "" {
			c.addf("%s.roles.%s: needs a provider", at, r)
		}
	}

	varsSchema, outputsSchema := c.contract(at, v)

	if v.Compiler != "" {
		if !compilerRE.MatchString(v.Compiler) {
			c.addf("%s.compiler: %q must name a compiler and its version, such as s3-buckets@1", at, v.Compiler)
		}
	}
	// A version that names a compiler may still list resources and output
	// expressions: its compiler then starts from them.
	if listsResources(v) {
		c.checkResources(at, v)
	}
	c.checkResourceDefaults(at, v)

	// Migrations: from an earlier version, renaming resources that exist.
	for i, m := range v.Migrations {
		mat := fmt.Sprintf("%s.migrations[%d]", at, i)
		from, ok := t.Versions[m.From]
		if !ok || m.From >= n {
			c.addf("%s.from: %d is not an earlier version", mat, m.From)
			continue
		}
		if v.Compiler != "" && len(m.Rename) > 0 {
			c.addf("%s.rename: a compiled version names its resources at compile time, so renames can't be checked", mat)
			continue
		}
		for _, old := range sortedKeys(m.Rename) {
			if from != nil {
				if _, ok := from.Resources[old]; !ok {
					c.addf("%s.rename: version %d has no resource %q", mat, m.From, old)
				}
			}
			if _, ok := v.Resources[m.Rename[old]]; !ok {
				c.addf("%s.rename: this version has no resource %q", mat, m.Rename[old])
			}
		}
	}

	if len(c.problems) > before {
		return Published{}, false
	}
	return c.compile(t, n, v, varsSchema, outputsSchema)
}

// listsResources is true for a version whose template lists its resources
// and output expressions: every version without a compiler, and one with a
// compiler that starts from them. A version that names a compiler and lists
// none declares its outputs as JSON Schemas instead.
func listsResources(v *Version) bool {
	return v.Compiler == "" || len(v.Resources) > 0
}

// checkResources checks a version's resources and outputs: types, roles,
// sharing, references and cycles. Publishing runs it on a template's own
// resources; Expand runs it on what a compiler made.
func (c *checker) checkResources(at string, v *Version) {
	// Resources: type, role and references.
	if len(v.Resources) == 0 {
		c.addf("%s.resources: at least one resource is required", at)
	}
	deps := map[string][]string{}
	for _, name := range sortedKeys(v.Resources) {
		r := v.Resources[name]
		rat := at + ".resources." + name
		if !identRE.MatchString(name) {
			c.addf("%s: resource names are lowercase letters, digits and '_'", rat)
		}
		if r == nil {
			c.addf("%s: is empty", rat)
			continue
		}
		if r.Type == "" {
			c.addf("%s.type: is required", rat)
		}
		role := r.Role
		if role == "" {
			role = DefaultRole
		}
		if _, ok := v.Roles[role]; !ok {
			c.addf("%s.role: unknown role %q (roles: %s)", rat, role, strings.Join(sortedKeys(v.Roles), ", "))
		}
		if r.Lookup != nil {
			c.checkLookup(rat, r)
		}
		for _, f := range r.Locked {
			if _, ok := r.Properties[f]; !ok {
				c.addf("%s.locked: %q is not one of its properties", rat, f)
			}
		}
		for k := range r.Configurable {
			if k != "allow" && k != "except" {
				c.addf("%s.configurable: only allow or except, got %q", rat, k)
			}
		}
		if r.Share != nil {
			key, ok := r.Share["key"].(map[string]any)
			if !ok || len(key) == 0 || len(r.Share) != 1 {
				c.addf("%s.share: must be {key: {name: value, ...}}, the identity other intents share on", rat)
			}
			WalkStrings(key, rat+".share.key", func(p, s string) {
				refs, _, _ := ParseRefs(s)
				for _, ref := range refs {
					if ref.Namespace != NSVars && ref.Namespace != NSResolved {
						c.addf("%s: a share key can only use vars and resolved, not %s", p, ref)
					}
				}
			})
		}
		for _, d := range r.DependsOn {
			if _, ok := v.Resources[d]; !ok {
				c.addf("%s.depends_on: unknown resource %q", rat, d)
			}
			deps[name] = append(deps[name], d)
		}
		parts := map[string]any{
			"properties": anyMap(r.Properties), "share": anyMap(r.Share),
			"tags": anyMap(r.Tags), "dimensions": anyMap(r.Dimensions), "lookup": anyMap(r.Lookup),
		}
		for _, part := range sortedKeys(parts) {
			WalkStrings(parts[part], rat+"."+part, func(p, s string) {
				for _, ref := range c.refs(p, s, v) {
					if ref.Namespace != NSVars && ref.Namespace != NSResolved {
						deps[name] = append(deps[name], ref.Namespace)
					}
				}
			})
		}
	}
	if cycle := findCycle(deps); cycle != nil {
		c.addf("%s.resources: dependency cycle: %s", at, strings.Join(cycle, " -> "))
	}

	// Outputs: references must point at something that exists.
	WalkStrings(v.Outputs, at+".outputs", func(p, s string) { c.refs(p, s, v) })

}

// checkLookup checks a resource that already exists. Trellis only
// finds it, so nothing that says how to make or change one makes sense.
func (c *checker) checkLookup(at string, r *Resource) {
	if len(r.Lookup) == 0 {
		c.addf("%s.lookup: must say what to look for, such as {name: ...}", at)
	}
	for what, set := range map[string]bool{
		"properties": len(r.Properties) > 0, "tags": len(r.Tags) > 0, "share": r.Share != nil,
		"stateful": r.Stateful, "locked": len(r.Locked) > 0, "configurable": len(r.Configurable) > 0,
	} {
		if set {
			c.addf("%s.%s: a lookup finds a resource that exists; it can't set anything on it", at, what)
		}
	}
}

// checkResourceDefaults checks the defaults every resource gets.
func (c *checker) checkResourceDefaults(at string, v *Version) {
	WalkStrings(v.ResourceDefaults, at+".resource_defaults", func(p, s string) {
		for _, ref := range c.refs(p, s, v) {
			if ref.Namespace != NSVars && ref.Namespace != NSResolved {
				c.addf("%s: resource_defaults can only use vars and resolved, not %s", p, ref)
			}
		}
	})
	for k := range v.ResourceDefaults {
		if k != "tags" && k != "dimensions" && k != "properties" {
			c.addf("%s.resource_defaults: only tags, dimensions or properties, got %q", at, k)
		}
	}
}

// contract builds the version's vars and outputs JSON Schemas, and checks
// each var's schema and default.
func (c *checker) contract(at string, v *Version) (map[string]any, map[string]any) {
	props := map[string]any{}
	var required []string
	for _, name := range sortedKeys(v.Vars) {
		vat := at + ".vars." + name
		attrs := v.Vars[name]
		if !varRE.MatchString(name) {
			c.addf("%s: var names start with a lowercase letter and contain letters, digits or '_'", vat)
		}
		s := map[string]any{}
		for k, val := range attrs {
			if !trellisVarKeys[k] {
				s[k] = val
			}
		}
		flag := func(key string) bool {
			val, has := attrs[key]
			if !has {
				return false
			}
			b, ok := val.(bool)
			if !ok {
				c.addf("%s.%s: must be true or false", vat, key)
			}
			return b
		}
		if _, has := attrs["lookup"]; has {
			c.addf("%s.lookup: lookup vars are not supported yet", vat)
		}
		if flag("secret") {
			if t, has := s["type"]; has && t != "string" {
				c.addf("%s: a secret var must be a string (a vault reference)", vat)
			}
			if _, has := s["pattern"]; has {
				c.addf("%s.pattern: a secret var's pattern is fixed to %q", vat, SecretPattern)
			}
			if _, has := s["default"]; has {
				c.addf("%s.default: a secret var can't have a default", vat)
			}
			s["type"], s["pattern"], s[KeySecret] = "string", SecretPattern, true
		}
		if flag("dimension") {
			s[KeyDimension] = true
		}
		if flag("immutable") {
			s[KeyImmutable] = true
		}
		_, hasDefault := s["default"]
		req := !hasDefault
		if _, has := attrs["required"]; has {
			req = flag("required")
		}
		if req && hasDefault {
			c.addf("%s: a required var can't have a default", vat)
		}
		if req {
			required = append(required, name)
		}
		norm, err := NormalizeValue(s)
		if err != nil {
			c.addf("%s: %v", vat, err)
			continue
		}
		s = norm.(map[string]any)

		// The var's own schema must compile, and its default must satisfy it.
		check := map[string]any{}
		for k, val := range s {
			if k != "default" {
				check[k] = val
			}
		}
		sch, err := CompileSchema(check)
		if err != nil {
			c.addf("%s: not a valid JSON Schema: %v", vat, oneLine(err))
			continue
		}
		if def, has := s["default"]; has {
			for _, fe := range ValidateSchema(sch, def, "default") {
				c.addf("%s.%s: the default doesn't satisfy the var's own schema: %s", vat, fe.Field, fe.Message)
			}
		}
		props[name] = s
	}
	if required == nil {
		required = []string{}
	}
	vars := map[string]any{
		"type": "object", "additionalProperties": false,
		"required": required, "properties": props,
	}

	if len(v.IdempotencyKeys) > 0 {
		seen := map[string]bool{}
		for _, key := range v.IdempotencyKeys {
			attrs, exists := v.Vars[key]
			if !exists || seen[key] {
				c.addf("%s.idempotency_keys: %q must name a distinct input var", at, key)
				continue
			}
			seen[key] = true
			if attrs["secret"] == true || attrs["type"] != "string" || attrs["required"] == false {
				c.addf("%s.idempotency_keys: %q must be a non-secret required string", at, key)
			}
			if _, hasDefault := attrs["default"]; hasDefault && attrs["required"] != true {
				c.addf("%s.idempotency_keys: %q must be required", at, key)
			}
			if attrs["immutable"] != true {
				c.addf("%s.idempotency_keys: %q must be immutable", at, key)
			}
		}
		vars["x-idempotency-keys"] = v.IdempotencyKeys
	}

	// Outputs: an output that is exactly one var reference has that var's type.
	// Resource outputs get their types from provider schemas. A
	// compiled version declares each output's JSON Schema itself.
	oprops := map[string]any{}
	for _, name := range sortedKeys(v.Outputs) {
		if !listsResources(v) {
			oprops[name] = c.outputSchema(at+".outputs."+name, v.Outputs[name])
			continue
		}
		s := map[string]any{}
		if str, ok := v.Outputs[name].(string); ok {
			if refs, exact, err := ParseRefs(str); err == nil && exact && refs[0].Namespace == NSVars && len(refs[0].Path) == 1 {
				if vs, ok := props[refs[0].Path[0]].(map[string]any); ok {
					for _, k := range []string{"type", "items", "enum", "format"} {
						if val, has := vs[k]; has {
							s[k] = val
						}
					}
				}
			}
		}
		oprops[name] = s
	}
	outputs := map[string]any{
		"type": "object", "additionalProperties": false,
		"required": sortedKeys(v.Outputs), "properties": oprops,
	}
	return vars, outputs
}

// outputSchema checks one output schema of a compiled version.
func (c *checker) outputSchema(at string, v any) map[string]any {
	s, ok := v.(map[string]any)
	if !ok {
		c.addf("%s: a compiled version's output is a JSON Schema, such as {type: string}", at)
		return map[string]any{}
	}
	norm, err := NormalizeValue(s)
	if err != nil {
		c.addf("%s: %v", at, err)
		return map[string]any{}
	}
	s = norm.(map[string]any)
	if _, err := CompileSchema(s); err != nil {
		c.addf("%s: not a valid JSON Schema: %v", at, oneLine(err))
	}
	return s
}

// refs parses the references in s and checks each one exists.
func (c *checker) refs(path, s string, v *Version) []Ref {
	refs, _, err := ParseRefs(s)
	if err != nil {
		c.addf("%s: %v", path, err)
		return nil
	}
	for _, r := range refs {
		switch r.Namespace {
		case NSVars:
			if _, ok := v.Vars[r.Path[0]]; !ok || len(r.Path) != 1 {
				c.addf("%s: %s: unknown var %q", path, r, strings.Join(r.Path, "."))
			}
		case NSResolved:
			if _, ok := v.Roles[r.Path[0]]; !ok || len(r.Path) != 2 {
				c.addf("%s: %s: must be ${resolved.<role>.<key>} with a known role", path, r)
			}
		default:
			if _, ok := v.Resources[r.Namespace]; !ok {
				c.addf("%s: %s: unknown namespace or resource %q (namespaces: vars, resolved)", path, r, r.Namespace)
			} else if len(r.Path) != 1 {
				c.addf("%s: %s: must be ${<resource>.<Output>}", path, r)
			}
		}
	}
	return refs
}

// compile turns a checked version into its catalog row.
func (c *checker) compile(t *Template, n int, v *Version, vars, outputs map[string]any) (Published, bool) {
	body := map[string]any{
		"schema": TemplateSchema, "name": t.Name, "graph_type": t.GraphType, "version": n,
		"roles": v.Roles, "resources": v.Resources, "outputs": anyMap(v.Outputs),
		"resource_defaults": anyMap(v.ResourceDefaults), "migrations": v.Migrations,
	}
	if v.Placement != nil {
		body["placement"] = v.Placement
	}
	if v.Compiler != "" {
		// Expand checks a compiler's references against the var names.
		body["compiler"], body["vars"] = v.Compiler, sortedKeys(v.Vars)
		if !listsResources(v) {
			delete(body, "resources")
		}
	}
	// Encode through JSON once so struct fields become plain JSON with the
	// template's own names, then normalise every number.
	tmpl, err := compiledJSON(body)
	if err != nil {
		c.addf("versions.%d: %v", n, err)
		return Published{}, false
	}
	contract, err := EncodeJSON(map[string]any{"vars": vars, "outputs": outputs})
	if err != nil {
		c.addf("versions.%d: %v", n, err)
		return Published{}, false
	}
	// The hash covers everything a published version promises: its contract
	// and its implementation. Status, owners and layout aren't part of it.
	hashed, err := EncodeJSON(map[string]any{"contract": json.RawMessage(contract), "template": json.RawMessage(tmpl)})
	if err != nil {
		c.addf("versions.%d: %v", n, err)
		return Published{}, false
	}
	sum := sha256.Sum256(hashed)
	return Published{
		Name: t.Name, Version: int32(n), Status: v.Status,
		Contract: contract, Template: tmpl, ContentHash: hex.EncodeToString(sum[:]),
	}, true
}

func compiledJSON(body map[string]any) ([]byte, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	v, err := DecodeJSON(raw)
	if err != nil {
		return nil, err
	}
	norm, err := NormalizeValue(v)
	if err != nil {
		return nil, err
	}
	return EncodeJSON(norm)
}

// findCycle returns one dependency cycle, or nil.
func findCycle(deps map[string][]string) []string {
	const (
		unseen = iota
		visiting
		done
	)
	state := map[string]int{}
	var stack []string
	var visit func(n string) []string
	visit = func(n string) []string {
		state[n] = visiting
		stack = append(stack, n)
		next := append([]string(nil), deps[n]...)
		sort.Strings(next)
		for _, d := range next {
			switch state[d] {
			case visiting:
				for i, s := range stack {
					if s == d {
						return append(append([]string(nil), stack[i:]...), d)
					}
				}
			case unseen:
				if cyc := visit(d); cyc != nil {
					return cyc
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[n] = done
		return nil
	}
	for _, n := range sortedKeys(deps) {
		if state[n] == unseen {
			if cyc := visit(n); cyc != nil {
				return cyc
			}
		}
	}
	return nil
}

func anyMap[V any](m map[string]V) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedInts[V any](m map[int]V) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	return keys
}

func oneLine(err error) string {
	return strings.Join(strings.Fields(err.Error()), " ")
}
