// Package plan works out what must change in the graph to give one intent
// the resources it wants. It is pure: no database, no cloud, no clock.
//
// Diff is the whole package. For each wanted resource it decides:
//
//	reuse   the intent already has this node: keep it, or update it
//	share   another intent owns a node with the same identity: join it
//	create  nobody has it: make a new node
//
// Then it closes the nodes the intent no longer wants, or hands them over if
// others still use them (handover.go), and links each node to the ones it
// depends on. Those links are the DAG the reconciler follows.
package plan

import (
	"github.com/ssg721/trellis/internal/core"
)

// An intent uses a node as its owner or as a consumer. A node has exactly one
// owner, the only intent that may change it: the one that created it, until it
// hands the node over.
const (
	Owner    = "owner"
	Consumer = "consumer"
)

// Current is the part of the graph that matters to one intent.
type Current struct {
	Nodes     []LiveNode             // the nodes it uses
	Edges     []Edge                 // the dependencies of the nodes it owns
	Shareable map[string]NodeVersion // by resource name: another intent's node it could join
	Heirs     map[string]Handover    // by node id: who owns next the nodes it is Leaving
}

// LiveNode is a live node an intent uses, as the graph holds it.
type LiveNode struct {
	ResourceName string
	Role         string // Owner or Consumer
	Members      int    // intents using the node, this one included
	NodeVersion
}

// GraphChange is the compiler's plan: what /plans will show and what
// apply_change writes, in one call.
type GraphChange struct {
	GraphID    int64         `json:"graph_id"`
	IntentID   string        `json:"intent_id"`
	Generation int64         `json:"generation"`
	Resolved   core.Resolved `json:"resolved"`
	Close      []string      `json:"close"`
	Open       []NodeVersion `json:"open"`
	CloseEdges []string      `json:"close_edges"`
	OpenEdges  []Edge        `json:"open_edges"`
	Membership []Membership  `json:"membership"`
	// Handover is about other intents' part of the graph, so apply_change
	// takes it apart from this intent's change.
	Handover []Handover `json:"-"`
	// Outputs are the intent's output expressions for this generation: the
	// template's, or what its compiler made. Not part of the
	// graph: an otherwise empty change still records them.
	Outputs map[string]any `json:"outputs,omitempty"`

	membershipChanged bool
}

// Empty is true when applying the change would write nothing to the graph.
func (c GraphChange) Empty() bool {
	return len(c.Close) == 0 && len(c.Open) == 0 && len(c.CloseEdges) == 0 &&
		len(c.OpenEdges) == 0 && len(c.Handover) == 0 && !c.membershipChanged
}

// NodeVersion is one version of a node: the desired state of one resource.
type NodeVersion struct {
	NodeID     string         `json:"node_id"`
	Provider   string         `json:"provider"`
	Type       string         `json:"type"`
	Kind       string         `json:"kind"`
	Target     map[string]any `json:"target"`
	Identity   map[string]any `json:"identity"`
	Properties map[string]any `json:"properties"`
	Tags       map[string]any `json:"tags"`
	Dimensions map[string]any `json:"dimensions"`
}

// Edge says one node depends on another.
type Edge struct {
	EdgeID     string `json:"edge_id"`
	FromNodeID string `json:"from_node_id"` // depends on ...
	ToNodeID   string `json:"to_node_id"`   // ... this node
}

// Membership says which node backs one resource of an intent.
type Membership struct {
	ResourceName string `json:"resource_name"`
	NodeID       string `json:"node_id"`
	Role         string `json:"role"`
}
