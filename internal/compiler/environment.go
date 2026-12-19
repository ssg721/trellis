package compiler

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/ssg721/trellis/internal/compiler/resolver"
	"github.com/ssg721/trellis/internal/core"
)

// environment returns where each role's resources go: a provider and a
// concrete target, such as an AWS account and region. The same intent type
// gives the same resources everywhere; only this differs.
//
// Targets are frozen on the intent: a role resolved by an earlier compile is
// never resolved again, so a remap moves nothing that exists.
func (c *Compiler) environment(ctx context.Context, in intent, tmpl *core.CompiledTemplate) (core.Resolved, error) {
	name := "" // the static resolver, for a template without placement
	if tmpl.Placement != nil {
		name = tmpl.Placement.Resolver
	}
	res, err := c.resolvers.Get(name)
	if err != nil {
		return nil, asCompileError(err)
	}
	environment := maps.Clone(in.environment)
	for _, role := range slices.Sorted(maps.Keys(tmpl.Roles)) {
		if _, frozen := environment[role]; frozen {
			continue
		}
		provider := tmpl.Roles[role]
		out, err := res.Resolve(ctx, resolver.Request{
			Role: role, Provider: provider,
			ResourceTypes: resourceTypes(tmpl, role), Placement: placement(tmpl, in.vars, role),
		})
		if err != nil {
			return nil, asCompileError(err)
		}
		environment[role] = core.RoleTarget{Provider: provider, Target: out.Target, ResolverVersion: out.Version}
	}
	return environment, c.checkAllowed(ctx, in.team, environment)
}

// placement is what the user said about where one role goes: the placement
// vars, then that role's overrides. It reaches the resolver unread.
func placement(tmpl *core.CompiledTemplate, vars map[string]any, role string) map[string]any {
	p := map[string]any{}
	if tmpl.Placement == nil {
		return p
	}
	for _, name := range tmpl.Placement.Vars {
		if v, ok := vars[name]; ok {
			p[name] = v
		}
	}
	if tmpl.Placement.Overrides != "" {
		all, _ := vars[tmpl.Placement.Overrides].(map[string]any)
		mine, _ := all[role].(map[string]any)
		maps.Copy(p, mine)
	}
	return p
}

// resourceTypes lists the types of one role's resources, by resource name.
func resourceTypes(tmpl *core.CompiledTemplate, role string) []string {
	var types []string
	for _, name := range slices.Sorted(maps.Keys(tmpl.Resources)) {
		r := tmpl.Resources[name]
		if r.Role == role || (r.Role == "" && role == core.DefaultRole) {
			types = append(types, r.Type)
		}
	}
	return types
}

// checkAllowed refuses a target outside the team's allowlist. Each target
// must contain one of the team's partial targets; a team without any is not
// restricted.
func (c *Compiler) checkAllowed(ctx context.Context, team string, environment core.Resolved) error {
	rows, err := c.q.TeamTargets(ctx, team)
	if err != nil || len(rows) == 0 {
		return err
	}
	allowed := make([]map[string]any, 0, len(rows))
	for _, raw := range rows {
		v, err := core.DecodeJSON(raw)
		if err != nil {
			return err
		}
		partial, _ := v.(map[string]any)
		allowed = append(allowed, partial)
	}
	for _, role := range slices.Sorted(maps.Keys(environment)) {
		target := environment[role].Target
		if !slices.ContainsFunc(allowed, func(partial map[string]any) bool { return contains(target, partial) }) {
			return &core.CompileError{Class: core.OutcomeActionRequired, Code: "TARGET_NOT_ALLOWED",
				Message: fmt.Sprintf("team %s may not use the target its placement gives role %s", team, role)}
		}
	}
	return nil
}

func contains(target, partial map[string]any) bool {
	for k, v := range partial {
		if fmt.Sprint(target[k]) != fmt.Sprint(v) {
			return false
		}
	}
	return true
}

// asCompileError turns a classified resolver error into a compile error.
func asCompileError(err error) error {
	var re *resolver.Error
	if errors.As(err, &re) {
		return &core.CompileError{Class: re.Class, Code: re.Code, Message: re.Message}
	}
	return err
}
