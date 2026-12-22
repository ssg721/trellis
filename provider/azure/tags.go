package azure

import (
	"fmt"
	"maps"
	"strings"

	"github.com/google/uuid"
)

// nodeTag marks a resource as Trellis's, and says which node it is. It isn't
// trellis:node_id, as on AWS: some Azure services refuse a colon.
const nodeTag = "trellis-node-id"

// isOurs reports whether a resource has this node's tag.
func isOurs(now map[string]any, node uuid.UUID) bool {
	for k, v := range tagsOf(now) {
		if strings.EqualFold(k, nodeTag) {
			return v == node.String()
		}
	}
	return false
}

// tags are all the tags the resource should have. A deployment replaces
// every tag, so the ones other people or Azure put on it are sent again.
func (r *resource) tags(now map[string]any) map[string]string {
	want := tagsOf(r.Properties)
	maps.Copy(want, asTags(r.Tags))
	want[nodeTag] = r.NodeID.String()

	ours := map[string]bool{} // in lower case: Azure ignores the case of tag names
	for _, set := range []map[string]string{want, tagsOf(r.Previous.Properties), asTags(r.Previous.Tags)} {
		for k := range set {
			ours[strings.ToLower(k)] = true
		}
	}
	for k, v := range tagsOf(now) {
		if !ours[strings.ToLower(k)] {
			want[k] = v
		}
	}
	return want
}

func tagsOf(resource map[string]any) map[string]string {
	tags, _ := resource["tags"].(map[string]any)
	return asTags(tags)
}

func asTags(tags map[string]any) map[string]string {
	out := make(map[string]string, len(tags))
	for k, v := range tags {
		out[k] = fmt.Sprint(v)
	}
	return out
}
