package plan

import (
	"slices"

	"github.com/ssg721/trellis/internal/core"
)

// A shared node outlives its owner. When the owner stops using it and others
// still do, one of them becomes the owner:
//
//	Current.Leaving   which nodes need a new owner
//	Heir.TakeOver     whether an intent can be that owner
//	Current.Heirs     the new owners found, for Diff to use
//
// Finding the candidates takes a database, so the compiler does that between
// Leaving and Diff. The rules are all here.

// Heir is an intent that uses a node as a consumer and could own it next.
type Heir struct {
	IntentID   string
	Generation int64
	Nodes      []LiveNode      // the nodes it uses
	Wanted     []core.Rendered // the resources it asks for
}

// Handover gives a node to a new owner. The node's settings stay as they are.
type Handover struct {
	NodeID     string         `json:"node_id"`
	IntentID   string         `json:"intent_id"`  // the new owner
	Generation int64          `json:"generation"` // the new owner's when this was planned
	Dimensions map[string]any `json:"dimensions"` // the new owner's: operators find the node by them
	DependsOn  []string       `json:"-"`          // the nodes it needs, by the new owner's template
}

// Leaving lists the nodes the intent owns and no longer wants, but others
// still use. Diff refuses the change unless each has one of Heirs.
func (c Current) Leaving(wanted []core.Rendered) []NodeVersion {
	var leaving []NodeVersion
	for _, n := range c.dropped(wanted) {
		if n.usedByOthers() {
			leaving = append(leaving, n.NodeVersion)
		}
	}
	return leaving
}

// TakeOver returns how the heir would own the node, and false if it can't.
//
// It can if its own settings give exactly this node. They did when it joined,
// but the owner may have changed the node since. An heir with other settings
// would put them back for everybody at its next update.
func (h Heir) TakeOver(node NodeVersion) (Handover, bool) {
	nodeOf := make(map[string]string, len(h.Nodes))
	for _, n := range h.Nodes {
		nodeOf[n.ResourceName] = n.NodeID
	}
	i := slices.IndexFunc(h.Wanted, func(r core.Rendered) bool { return nodeOf[r.Name] == node.NodeID })
	if i < 0 {
		return Handover{}, false
	}
	resource := h.Wanted[i]

	asOwner, err := desiredNode(resource, node.NodeID, nodeOf)
	if err != nil || !asOwner.sameSettings(node) {
		return Handover{}, false
	}
	dependsOn, err := nodesOf(resource.DependsOn, nodeOf)
	if err != nil {
		return Handover{}, false
	}
	return Handover{NodeID: node.NodeID, IntentID: h.IntentID, Generation: h.Generation,
		Dimensions: asOwner.Dimensions, DependsOn: dependsOn}, true
}
