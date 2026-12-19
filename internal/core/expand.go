package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Compiled is what a compiler makes for one intent: its
// resources and its output expressions, in the template's own form. Values
// may hold ${vars.…}, ${resolved.…} and ${<resource>.<Output>}, which Render
// fills or defers exactly as for a template's own resources.
type Compiled struct {
	Resources map[string]CompiledResource
	Outputs   map[string]any
}

// Expand checks what a compiled version's compiler made, with the checks a
// template's own resources get when it is published, and returns the
// version with its resources and output expressions filled in. A problem is
// the compiler's, not the request's: invalid, saying what is wrong.
func Expand(t *CompiledTemplate, made Compiled) (*CompiledTemplate, error) {
	if t.Compiler == "" {
		return nil, fmt.Errorf("%s@%d has no compiler", t.Name, t.Version)
	}
	// One JSON form, as a published template has: numbers become json.Number.
	raw, err := json.Marshal(map[string]any{"resources": made.Resources, "outputs": made.Outputs})
	if err != nil {
		return nil, compilerFault(t, []string{err.Error()})
	}
	v, err := DecodeJSON(raw)
	if err != nil {
		return nil, err
	}
	norm, err := NormalizeValue(v)
	if err != nil {
		return nil, compilerFault(t, []string{err.Error()})
	}
	canonical, err := EncodeJSON(norm)
	if err != nil {
		return nil, err
	}

	// Check it as a version whose resources were written by hand.
	var body struct {
		Resources map[string]*Resource `json:"resources"`
		Outputs   map[string]any       `json:"outputs"`
	}
	if err := decodeNumbers(canonical, &body); err != nil {
		return nil, err
	}
	vars := make(map[string]map[string]any, len(t.Vars))
	for _, name := range t.Vars {
		vars[name] = map[string]any{}
	}
	version := &Version{Roles: t.Roles, Vars: vars, ResourceDefaults: t.ResourceDefaults,
		Resources: body.Resources, Outputs: body.Outputs}
	c := &checker{}
	c.checkResources(t.Compiler, version)
	for _, name := range sortedKeys(t.Outputs) {
		if _, ok := body.Outputs[name]; !ok {
			c.addf("%s.outputs: no value for the declared output %q", t.Compiler, name)
		}
	}
	for _, name := range sortedKeys(body.Outputs) {
		if _, ok := t.Outputs[name]; !ok {
			c.addf("%s.outputs: %q is not a declared output", t.Compiler, name)
		}
	}
	if len(c.problems) > 0 {
		return nil, compilerFault(t, c.problems)
	}

	var filled struct {
		Resources map[string]CompiledResource `json:"resources"`
	}
	if err := decodeNumbers(canonical, &filled); err != nil {
		return nil, err
	}
	out := *t
	out.Resources, out.Outputs = filled.Resources, body.Outputs
	return &out, nil
}

// compilerFault is a compiler's mistake. The same spec and the same code
// always make it again, so it is invalid: nothing to retry.
func compilerFault(t *CompiledTemplate, problems []string) error {
	return &CompileError{Class: OutcomeInvalid, Code: "COMPILER_OUTPUT_INVALID",
		Message: fmt.Sprintf("the compiler of %s@%d made something a template couldn't hold: %s",
			t.Name, t.Version, strings.Join(problems, "; "))}
}

func decodeNumbers(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return dec.Decode(v)
}
