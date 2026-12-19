package aws

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/ssg721/trellis/provider"
)

// nodeTag marks a resource as Trellis's, and says which node it is.
const nodeTag = "trellis:node_id"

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
			return nil, errReplace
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
			return nil, errReplace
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

// patchTags keeps tags other people or AWS put on the resource.
func (t *resourceType) patchTags(req provider.Request, now map[string]any) (map[string]string, bool) {
	tags := t.readTags(now[t.tagsIn])
	changed := false
	want := t.wantedTags(req)
	before := t.readTags(req.Previous.Properties[t.tagsIn])
	for k := range req.Previous.Tags {
		before[k] = ""
	}
	for k := range before {
		if _, keep := want[k]; !keep {
			if _, there := tags[k]; there {
				delete(tags, k)
				changed = true
			}
		}
	}
	for k, v := range want {
		if have, there := tags[k]; !there || have != v {
			tags[k] = v
			changed = true
		}
	}
	maps.DeleteFunc(tags, func(k, _ string) bool { return strings.HasPrefix(k, "aws:") }) // AWS's own can't be written
	return tags, changed
}

func (t *resourceType) wantedTags(req provider.Request) map[string]string {
	tags := t.readTags(req.Properties[t.tagsIn])
	for k, v := range req.Tags {
		tags[k] = text(v)
	}
	tags[nodeTag] = req.NodeID.String()
	return tags
}

// node is the node a resource belongs to, or "".
func (t *resourceType) node(now map[string]any) string { return t.readTags(now[t.tagsIn])[nodeTag] }

func (t *resourceType) readTags(v any) map[string]string {
	out := map[string]string{}
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			out[k] = text(x)
		}
	case []any:
		for _, x := range v {
			if tag, ok := x.(map[string]any); ok {
				out[text(tag["Key"])] = text(tag["Value"])
			}
		}
	}
	return out
}

func (t *resourceType) writeTags(tags map[string]string) any {
	if t.tagsAsMap {
		out := map[string]any{}
		for k, v := range tags {
			out[k] = v
		}
		return out
	}
	out := []any{}
	for _, k := range slices.Sorted(maps.Keys(tags)) {
		out = append(out, map[string]any{"Key": k, "Value": tags[k]})
	}
	return out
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
	a, b := text(want), text(have)
	if a == b {
		return true
	}
	x, errX := strconv.ParseFloat(a, 64)
	y, errY := strconv.ParseFloat(b, 64)
	return errX == nil && errY == nil && x == y
}

func same(a, b any) bool { return encode(a) == encode(b) }

func text(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case json.Number:
		return v.String()
	}
	return fmt.Sprint(v)
}

// encode writes JSON as it is: no <, > or & escaped.
func encode(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err) // only maps, lists and plain values get here
	}
	return strings.TrimSpace(b.String())
}

func decode(s string) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	out := map[string]any{}
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("read the resource AWS returned: %w", err)
	}
	return out, nil
}

func hash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:16])
}

func trimException(code string) string { return strings.TrimSuffix(code, "Exception") }

// screaming turns AccessDenied into ACCESS_DENIED.
func screaming(name string) string {
	var b strings.Builder
	for i, r := range name {
		if i > 0 && r >= 'A' && r <= 'Z' {
			b.WriteByte('_')
		}
		b.WriteRune(r)
	}
	return strings.ToUpper(b.String())
}
