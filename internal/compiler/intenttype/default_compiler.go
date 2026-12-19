package intenttype

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/ssg721/trellis/internal/core"
)

// DefaultCompiler is the compiler of every intent type, and the base every
// owner's compiler is built on.
//
// A compile runs three steps, in this order:
//
//	Validate(in)                 check vars beyond what the contract can say
//	Resources(in)                the resources this intent wants
//	Outputs(in, resources)       the output expressions, given those resources
//
// DefaultCompiler's steps do what a template says: no extra checks, the
// template's listed resources, its listed outputs.
//
// An owner overrides only the steps their type needs. Embed DefaultCompiler
// and define the methods to replace; the others stay the default's:
//
//	type V1 struct{ intenttype.DefaultCompiler }
//
//	// Resources replaces the default: one bucket per entry of vars.buckets.
//	func (V1) Resources(in intenttype.Input) (map[string]core.CompiledResource, error) { … }
//
// An override can still use the default, the way a subclass calls super:
//
//	func (c V1) Resources(in intenttype.Input) (map[string]core.CompiledResource, error) {
//	    res, err := c.DefaultCompiler.Resources(in) // the template's listed resources
//	    if err != nil {
//	        return nil, err
//	    }
//	    if in.Vars["dns_name"] == nil {
//	        delete(res, "dns_record") // only when the var is set
//	    }
//	    return res, nil
//	}
//
// Why overriding works in Go: the steps are called through the Compiler
// interface (see run in intenttype.go), so each call goes to the owner's
// method if it has one, and to the embedded DefaultCompiler's otherwise.
// DefaultCompiler's own methods never call each other, so an override is
// never bypassed.
//
// Owners decide *what* an intent wants. Resolving, identity, sharing,
// planning and the commit are not steps of a compiler, and can't be
// overridden.
type DefaultCompiler struct{}

// Validate checks the vars beyond what the contract's JSON Schema can say,
// such as a rule across two vars. The default checks nothing.
//
// Return InvalidVars to name the vars at fault; the intent is then failed
// with that message, as for any invalid spec.
func (DefaultCompiler) Validate(Input) error { return nil }

// Resources returns the resources this intent wants, keyed by resource
// name. The default returns a copy of the template's listed resources, so
// an override may change what it gets back.
//
// A version that lists no resources (it names a compiler instead) must
// override this step.
func (DefaultCompiler) Resources(in Input) (map[string]core.CompiledResource, error) {
	if len(in.Template.Resources) == 0 {
		return nil, fmt.Errorf("%s@%d lists no resources, so its compiler must override Resources", in.Template.Name, in.Template.Version)
	}
	out := map[string]core.CompiledResource{}
	return out, deepCopy(in.Template.Resources, &out)
}

// Outputs returns the intent's output expressions, given the resources
// Resources returned. The default returns a copy of the template's listed
// outputs.
//
// A version that lists no resources declares its outputs as JSON Schemas,
// not expressions, so its compiler must override this step. So must one
// whose Resources drops a resource the listed outputs refer to.
func (DefaultCompiler) Outputs(in Input, _ map[string]core.CompiledResource) (map[string]any, error) {
	if len(in.Template.Resources) == 0 {
		return nil, fmt.Errorf("%s@%d lists no resources, so its outputs are schemas and its compiler must override Outputs", in.Template.Name, in.Template.Version)
	}
	out := map[string]any{}
	return out, deepCopy(in.Template.Outputs, &out)
}

// isCompiler is how the Compiler interface insists on DefaultCompiler: only
// a type that embeds it has this method. A step added later then has a
// default in every owner's compiler, and none of them breaks.
func (DefaultCompiler) isCompiler() {}

// InvalidVars is the error Validate returns for vars that break one of the
// type's own rules. It fails the intent (invalid: only a new spec fixes it)
// and names the vars, never resources.
func InvalidVars(message string, vars ...string) *core.CompileError {
	ce := &core.CompileError{Class: core.OutcomeInvalid, Code: "INVALID_VARS", Message: message}
	for _, v := range vars {
		ce.Details = append(ce.Details, core.FieldError{Field: "vars." + v, Message: message})
	}
	return ce
}

// deepCopy copies src into dst through JSON, numbers kept as json.Number.
// A template is read once and shared by every compile of its version, so
// nothing a compiler returns may alias it.
func deepCopy(src, dst any) error {
	b, err := json.Marshal(src)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return dec.Decode(dst)
}
