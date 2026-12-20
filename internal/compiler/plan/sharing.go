package plan

import (
	"maps"
	"slices"

	"github.com/ssg721/trellis/internal/core"
)

// checkSharing enforces the one rule of sharing: the owner's configuration
// wins, so a consumer must want exactly what the node already is.
func checkSharing(decisions []decision) error {
	var conflicts []core.FieldError
	for _, d := range decisions {
		if d.action != share {
			continue
		}
		for _, c := range conflictsWithOwner(d) {
			if !slices.Contains(conflicts, c) {
				conflicts = append(conflicts, c)
			}
		}
	}
	if len(conflicts) == 0 {
		return nil
	}
	return &core.CompileError{Class: core.OutcomeInvalid, Code: "SHARED_RESOURCE_CONFLICT",
		Message: "a resource this intent shares already exists with a different configuration; its owner's configuration wins",
		Details: conflicts}
}

// conflictsWithOwner lists the differences between the node and what the
// consumer wants. It names the consumer's vars, through provenance: users
// never see resources.
func conflictsWithOwner(d decision) []core.FieldError {
	var out []core.FieldError
	for _, part := range []struct {
		name         string
		owner, wants map[string]any
	}{
		{"properties", d.existing.Properties, d.desired.Properties},
		{"tags", d.existing.Tags, d.desired.Tags},
	} {
		for _, field := range differingFields(part.owner, part.wants) {
			vars := d.resource.Provenance[part.name+"."+field]
			if len(vars) == 0 {
				out = append(out, core.FieldError{Field: "definition", Message: "this intent type sets a value the shared resource's owner doesn't"})
			}
			for _, v := range vars {
				out = append(out, core.FieldError{Field: "vars." + v, Message: "differs from the shared resource's owner"})
			}
		}
	}
	return out
}

// differingFields lists, sorted, the top-level fields whose values differ.
func differingFields(a, b map[string]any) []string {
	all := maps.Clone(a)
	if all == nil {
		all = map[string]any{}
	}
	maps.Copy(all, b)
	var out []string
	for _, field := range slices.Sorted(maps.Keys(all)) {
		if !core.SameJSON(a[field], b[field]) {
			out = append(out, field)
		}
	}
	return out
}

// checkSharedOnce refuses two resources of one intent that are the same shared
// resource, such as when two vars name the same bucket. A node has one owner,
// and an intent can't own it under one name and share it under another.
func checkSharedOnce(wanted []core.Rendered) error {
	var seen []core.Rendered
	for _, r := range wanted {
		if !r.Shared {
			continue
		}
		for _, s := range seen {
			if s.Type == r.Type && core.SameJSON(s.Identity, r.Identity) {
				return &core.CompileError{Class: core.OutcomeInvalid, Code: "SHARED_RESOURCE_CONFLICT",
					Message: "this intent asks for the same shared resource twice",
					Details: namedBy(s, r)}
			}
		}
		seen = append(seen, r)
	}
	return nil
}

// namedBy lists the vars that say which shared resource these are.
func namedBy(resources ...core.Rendered) []core.FieldError {
	var out []core.FieldError
	for _, r := range resources {
		for _, v := range r.Provenance[core.ShareKeyProvenance] {
			e := core.FieldError{Field: "vars." + v, Message: "names a shared resource this intent uses already"}
			if !slices.Contains(out, e) {
				out = append(out, e)
			}
		}
	}
	return out
}

// ErrInUse refuses to leave a node that others use and none of them can own.
var ErrInUse error = &core.CompileError{Class: core.OutcomeActionRequired, Code: "RESOURCE_IN_USE",
	Message: "a shared resource of this intent is used by other intents, and none of them can take it over as it is now; " +
		"it can't be removed or re-keyed until they leave, or one of them asks for the same settings"}
