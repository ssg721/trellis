package cloudcontrol

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/internal/awserr"
	"github.com/ssg721/trellis/provider/aws/internal/props"
)

// desired is the whole resource as it should be: its properties, its tags
// and the tag that marks it as ours.
func (t *resourceType) desired(req provider.Request) map[string]any {
	out := maps.Clone(req.Properties)
	if out == nil {
		out = map[string]any{}
	}
	if t.taggable {
		out[t.tagsIn] = t.writeTags(t.wantedTags(req))
	}
	return out
}

// op is one step of a JSON Patch (RFC 6902), the form updates take.
type op struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value,omitempty"`
}

// patch is what must change for now to match the request. It changes only
// what the request sets, or what the last one set and this one dropped:
// AWS fills in many settings itself, and those stay as they are.
func (t *resourceType) patch(req provider.Request, now map[string]any) ([]op, error) {
	var ops, hidden []op
	for _, k := range slices.Sorted(maps.Keys(req.Properties)) {
		if t.taggable && k == t.tagsIn {
			continue
		}
		want := req.Properties[k]
		have, shown := now[k]
		was, hadBefore := req.Previous.Properties[k]
		// A changed setting is written even if it looks right: AWS may
		// list things in another order, and order can matter.
		changed := !hadBefore || !same(was, want)
		set := op{Op: "add", Path: path(k), Value: want}
		switch {
		case shown && matches(want, have) && !(hadBefore && changed):
		case !shown && t.writeOnly[k] && !(hadBefore && changed):
			// Can't be compared. AWS needs it again if anything else changes.
			if !t.createOnly[k] {
				hidden = append(hidden, set)
			}
		case t.createOnly[k] && !(shown && matches(want, have)):
			return nil, awserr.ErrReplace
		case t.createOnly[k]:
		default:
			ops = append(ops, set)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(req.Previous.Properties)) {
		_, wanted := req.Properties[k]
		_, shown := now[k]
		if wanted || !shown || t.taggable && k == t.tagsIn {
			continue
		}
		if t.createOnly[k] {
			return nil, awserr.ErrReplace
		}
		ops = append(ops, op{Op: "remove", Path: path(k)})
	}
	if t.taggable && t.retaggable {
		if tags, changed := t.patchTags(req, now); changed {
			ops = append(ops, op{Op: "add", Path: path(t.tagsIn), Value: t.writeTags(tags)})
		}
	}
	if len(ops) > 0 {
		ops = append(ops, hidden...)
	}
	return ops, nil
}

func path(property string) string {
	return "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(property)
}

// matches reports whether have is what want asks for. AWS may add settings
// want doesn't mention, list things in another order, or write 30 as "30".
func matches(want, have any) bool {
	switch want := want.(type) {
	case map[string]any:
		have, ok := have.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range want {
			if got, there := have[k]; !there || !matches(v, got) {
				return false
			}
		}
		return true
	case []any:
		have, ok := have.([]any)
		if !ok || len(have) != len(want) {
			return false
		}
		left := slices.Clone(have)
		for _, v := range want {
			i := slices.IndexFunc(left, func(got any) bool { return matches(v, got) })
			if i < 0 {
				return false
			}
			left = slices.Delete(left, i, i+1)
		}
		return true
	case nil:
		return have == nil
	}
	switch have.(type) {
	case nil, map[string]any, []any:
		return false
	}
	a, b := props.Text(want), props.Text(have)
	if a == b {
		return true
	}
	x, errX := strconv.ParseFloat(a, 64)
	y, errY := strconv.ParseFloat(b, 64)
	return errX == nil && errY == nil && x == y
}

func same(a, b any) bool { return props.Encode(a) == props.Encode(b) }
