package cloudcontrol

import (
	"maps"
	"slices"
	"strings"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/internal/props"
)

// nodeTag marks a resource as Trellis's, and says which node it is.
const nodeTag = "trellis:node_id"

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
		tags[k] = props.Text(v)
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
			out[k] = props.Text(x)
		}
	case []any:
		for _, x := range v {
			if tag, ok := x.(map[string]any); ok {
				out[props.Text(tag["Key"])] = props.Text(tag["Value"])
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
