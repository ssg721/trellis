// Package resolver turns a role's placement into a concrete target.
//
// A resolver is org code: it may know org conventions (what a functional
// domain is) that the core never does. The compiler calls it before taking
// any lock, and freezes the result on the intent.
package resolver

import (
	"context"
	"fmt"
	"os"

	"github.com/ssg721/trellis/internal/core"
)

// Request is everything a resolver gets for one role of one intent.
type Request struct {
	Role          string
	Provider      string
	ResourceTypes []string       // the types the role holds: "DNS lives in the network account" needs no override
	Placement     map[string]any // the effective placement vars, overrides applied; empty without placement
}

// Result is a concrete target, plus the resolver and data version that made it.
type Result struct {
	Target  map[string]any
	Version string
}

// Resolver is deterministic and side-effect free: the same request and
// version give the same target.
type Resolver interface {
	Resolve(ctx context.Context, req Request) (Result, error)
}

// Error is a classified resolver error: not mapped yet is
// action_required, malformed input is invalid, a timeout is transient.
type Error struct {
	Class   core.Outcome
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Static gives every role the same target. It places templates that import
// no placement fragment.
type Static struct {
	Target map[string]any
}

// DefaultStatic is the target the fake provider uses in development and tests.
var DefaultStatic = Static{Target: map[string]any{"account": "000000000000", "region": "local"}}

// Resolve returns a copy of the static target.
func (s Static) Resolve(_ context.Context, _ Request) (Result, error) {
	out := make(map[string]any, len(s.Target))
	for k, v := range s.Target {
		out[k] = v
	}
	return Result{Target: out, Version: "static"}, nil
}

// Registry finds a resolver by the name a placement fragment binds, such as
// "org/placement-resolver@1". The empty name is the static resolver.
type Registry map[string]Resolver

// Get returns the named resolver.
func (r Registry) Get(name string) (Resolver, error) {
	if res, ok := r[name]; ok {
		return res, nil
	}
	return nil, &Error{Class: core.OutcomeActionRequired, Code: "RESOLVER_MISSING",
		Message: fmt.Sprintf("no resolver %q is configured", name)}
}

// FromEnv builds the registry every program uses: the static and direct
// resolvers, plus org/placement-resolver@1 when TRELLIS_PLACEMENT_MAP names its mapping file.
func FromEnv() (Registry, error) {
	reg := Registry{"": DefaultStatic, DirectName: Direct{}}
	if path := os.Getenv("TRELLIS_PLACEMENT_MAP"); path != "" {
		m, err := NewMapping(path)
		if err != nil {
			return nil, err
		}
		reg[MappingName] = m
	}
	return reg, nil
}
