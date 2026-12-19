// Package intenttype holds the compilers of intent types: the
// code that decides what one intent wants.
//
// Most intent types need no code: their template lists the resources, and
// DefaultCompiler (default_compiler.go) returns them as written. A type that
// needs code names a Go compiler in its template (compiler: s3-buckets@1),
// registered in builtin. That compiler embeds DefaultCompiler and overrides
// only the steps it needs: Validate, Resources or Outputs.
//
// A compiler only decides *what* an intent wants. Where resources go
// (resolvers), how they are identified and shared, and how they reach the
// graph (core.Render, plan.Diff) stay the same for every type.
package intenttype

import (
	"errors"
	"fmt"
	"sort"

	"github.com/ssg721/trellis/internal/core"
)

// Compiler is what an intent type's code can change about a compile: the
// steps that decide what one intent wants. Every compiler embeds
// DefaultCompiler (default_compiler.go) and overrides only the steps its
// type needs; the unexported method makes embedding it the only way to
// satisfy this interface.
//
// A compiler must be pure and deterministic. It runs on every compile of
// every generation, in the API request and in trellis-compiler, so the same
// input must always give the same result: no clock, randomness, files,
// network or global state. A compiled version can't change once published,
// so a change in behaviour is a new compiler version (s3-buckets@2), and
// the old one stays registered while intents use it.
//
// Refer to vars with ${vars.<name>} rather than copying their values: the
// core then fills them in, and errors can name the var. Never copy a user's
// free text into a string: text holding ${…} would be read as a reference.
// Values the contract constrains (enums, patterns, numbers) are safe.
type Compiler interface {
	Validate(in Input) error
	Resources(in Input) (map[string]core.CompiledResource, error)
	Outputs(in Input, resources map[string]core.CompiledResource) (map[string]any, error)
	isCompiler()
}

// Input is what each step of a compiler gets for one intent.
type Input struct {
	// Template is the published version: roles, var names, listed
	// resources and outputs. It is shared by every compile of the version:
	// read it, never change it.
	Template *core.CompiledTemplate
	// Vars are the intent's stored vars: defaults filled in, valid against
	// the contract, numbers as json.Number.
	Vars map[string]any
}

// Default is the compiler of a version that names none.
var Default Compiler = DefaultCompiler{}

// Registry holds compilers by name and version, such as "s3-buckets@1".
type Registry map[string]Compiler

// Names lists the registered compilers, sorted.
func (r Registry) Names() []string {
	out := make([]string, 0, len(r))
	for name := range r {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Get returns the compiler a version names, or Default for one that names
// none. A missing compiler is action_required: the version was published
// by a program that has it, and this one must be deployed with it.
func (r Registry) Get(name string) (Compiler, error) {
	if name == "" {
		return Default, nil
	}
	if c, ok := r[name]; ok {
		return c, nil
	}
	return nil, &core.CompileError{Class: core.OutcomeActionRequired, Code: "COMPILER_MISSING",
		Message: fmt.Sprintf("no compiler %q is registered in this program", name)}
}

// Compile runs the version's compiler on one intent's vars and returns the
// version with its resources and output expressions. A named compiler's
// result goes through core.Expand, the checks a template's own resources
// get when it is published. Errors are *core.CompileError.
func (r Registry) Compile(t *core.CompiledTemplate, vars map[string]any) (*core.CompiledTemplate, error) {
	if t.Compiler == "" {
		// DefaultCompiler's steps would return the template's own resources
		// and outputs, checked when it was published: no need to copy them.
		return t, nil
	}
	c, err := r.Get(t.Compiler)
	if err != nil {
		return nil, err
	}
	made, err := run(c, Input{Template: t, Vars: vars})
	if err != nil {
		var ce *core.CompileError
		if errors.As(err, &ce) {
			return nil, ce
		}
		return nil, &core.CompileError{Class: core.OutcomeInvalid, Code: "COMPILER_FAILED",
			Message: fmt.Sprintf("the compiler of %s@%d failed: %v", t.Name, t.Version, err)}
	}
	return core.Expand(t, made)
}

// run runs a compiler's steps in order: Validate, Resources, Outputs. Each
// is called through the Compiler interface, so an owner's override is used
// where there is one and DefaultCompiler's step everywhere else. A panic
// becomes an error, so a bug in one intent type's code fails its intents,
// not the program.
func run(c Compiler, in Input) (made core.Compiled, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	if err := c.Validate(in); err != nil {
		return core.Compiled{}, err
	}
	resources, err := c.Resources(in)
	if err != nil {
		return core.Compiled{}, err
	}
	outputs, err := c.Outputs(in, resources)
	if err != nil {
		return core.Compiled{}, err
	}
	return core.Compiled{Resources: resources, Outputs: outputs}, nil
}
