package core

import (
	"fmt"
	"regexp"
	"strings"
)

// Expression namespaces. Anything else before the first dot must
// be a resource of the same version; an unknown name is an error, never
// guessed (room for other namespaces later).
const (
	NSVars     = "vars"
	NSResolved = "resolved"
)

// Ref is one ${…} reference.
type Ref struct {
	Namespace string   // "vars", "resolved" or a resource name
	Path      []string // the segments after the namespace
	Raw       string   // the text inside ${ }
}

func (r Ref) String() string { return "${" + r.Raw + "}" }

var segmentRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// ParseRefs finds every ${…} in s. exact is true when s is exactly one
// reference, which keeps the referenced value's type.
func ParseRefs(s string) (refs []Ref, exact bool, err error) {
	rest := s
	for {
		i := strings.Index(rest, "${")
		if i < 0 {
			break
		}
		j := strings.Index(rest[i:], "}")
		if j < 0 {
			return nil, false, fmt.Errorf("unterminated ${ in %q", s)
		}
		raw := strings.TrimSpace(rest[i+2 : i+j])
		ref, err := parseRef(raw)
		if err != nil {
			return nil, false, err
		}
		refs = append(refs, ref)
		rest = rest[i+j+1:]
	}
	exact = len(refs) == 1 && strings.TrimSpace(s) == refs[0].String()
	return refs, exact, nil
}

func parseRef(raw string) (Ref, error) {
	parts := strings.Split(raw, ".")
	if len(parts) < 2 {
		return Ref{}, fmt.Errorf("reference ${%s} needs a namespace and a name, such as ${vars.name}", raw)
	}
	for _, p := range parts {
		if !segmentRE.MatchString(p) {
			return Ref{}, fmt.Errorf("reference ${%s}: %q is not a valid name", raw, p)
		}
	}
	return Ref{Namespace: parts[0], Path: parts[1:], Raw: raw}, nil
}

// WalkStrings calls fn for every string inside v (maps, lists, scalars),
// with a dotted path for error messages.
func WalkStrings(v any, path string, fn func(path, s string)) {
	switch x := v.(type) {
	case string:
		fn(path, x)
	case map[string]any:
		for _, k := range sortedKeys(x) {
			WalkStrings(x[k], path+"."+k, fn)
		}
	case []any:
		for i, e := range x {
			WalkStrings(e, fmt.Sprintf("%s[%d]", path, i), fn)
		}
	}
}
