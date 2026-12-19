package core

import (
	"fmt"
	"strings"
)

// BindRefs rewrites every {"$ref": "<resource>.<Output>"} in v to point at
// the node behind that resource: {"$ref": {"node": "<node_id>", "output": …}}.
// After binding, the reconciler needs no resource names (a node may
// have different names in different intents).
func BindRefs(v any, nodeOf map[string]string) (any, error) {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := x[RefKey].(string); ok && len(x) == 1 {
			name, output, _ := strings.Cut(ref, ".")
			id, ok := nodeOf[name]
			if !ok {
				return nil, fmt.Errorf("reference %s: no node for resource %q", ref, name)
			}
			return map[string]any{RefKey: map[string]any{"node": id, "output": output}}, nil
		}
		out := make(map[string]any, len(x))
		for k, e := range x {
			b, err := BindRefs(e, nodeOf)
			if err != nil {
				return nil, err
			}
			out[k] = b
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			b, err := BindRefs(e, nodeOf)
			if err != nil {
				return nil, err
			}
			out[i] = b
		}
		return out, nil
	default:
		return v, nil
	}
}

// Lookup returns one output of one node, and whether it exists.
type Lookup func(nodeID, output string) (any, bool)

// FillRefs replaces every bound reference and $concat in v with values from
// lookup, as the reconciler does just before a provider call. It also
// returns every value it used, keyed "<node_id>.<output>": the reconciler
// stores them and calls again when one changes.
func FillRefs(v any, lookup Lookup) (any, map[string]any, error) {
	inputs := map[string]any{}
	out, err := fill(v, lookup, inputs)
	return out, inputs, err
}

// RefNodes lists the nodes v refers to.
func RefNodes(v any) []string {
	seen := map[string]bool{}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x[RefKey].(map[string]any); ok && len(x) == 1 {
				if id, ok := ref["node"].(string); ok {
					seen[id] = true
				}
				return
			}
			for _, e := range x {
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	return sortedKeys(seen)
}

func fill(v any, lookup Lookup, inputs map[string]any) (any, error) {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := x[RefKey].(map[string]any); ok && len(x) == 1 {
			node, _ := ref["node"].(string)
			output, _ := ref["output"].(string)
			val, ok := lookup(node, output)
			if !ok {
				return nil, fmt.Errorf("node %s has no output %q", node, output)
			}
			inputs[node+"."+output] = val
			return val, nil
		}
		if parts, ok := x[ConcatKey].([]any); ok && len(x) == 1 {
			var b strings.Builder
			for _, p := range parts {
				f, err := fill(p, lookup, inputs)
				if err != nil {
					return nil, err
				}
				b.WriteString(textOf(f))
			}
			return b.String(), nil
		}
		out := make(map[string]any, len(x))
		for k, e := range x {
			f, err := fill(e, lookup, inputs)
			if err != nil {
				return nil, err
			}
			out[k] = f
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			f, err := fill(e, lookup, inputs)
			if err != nil {
				return nil, err
			}
			out[i] = f
		}
		return out, nil
	default:
		return v, nil
	}
}
