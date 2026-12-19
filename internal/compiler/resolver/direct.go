package resolver

import (
	"context"
	"maps"
)

// DirectName is the resolver of a placement that already is a target.
const DirectName = "trellis/direct@1"

// Direct uses the placement vars as the target, as they are. It suits a
// template whose callers name the place themselves, such as an AWS account
// and region (fragment aws/account@1). A team's allowlist still applies.
type Direct struct{}

// Resolve returns a copy of the placement.
func (Direct) Resolve(_ context.Context, req Request) (Result, error) {
	return Result{Target: maps.Clone(req.Placement), Version: DirectName}, nil
}
