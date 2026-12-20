package plan

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/ssg721/trellis/internal/core"
)

// Diff compares what an intent wants with what the graph holds, and returns
// only the difference: an unchanged intent gives an empty change. newID makes
// the ids of new nodes and edges.
//
// It refuses, with a *core.CompileError, to share a node whose configuration
// differs or to share one twice (SHARED_RESOURCE_CONFLICT), and to leave one
// that others still use and none of them can own (RESOURCE_IN_USE).
func Diff(current Current, wanted []core.Rendered, newID func() string) (GraphChange, error) {
	if err := checkSharedOnce(wanted); err != nil {
		return GraphChange{}, err
	}
	decisions := decide(current, wanted, newID)
	nodeOf := nodeByResource(decisions)
	if err := setDesired(decisions, nodeOf); err != nil {
		return GraphChange{}, err
	}
	if err := checkSharing(decisions); err != nil {
		return GraphChange{}, err
	}

	change := GraphChange{Close: []string{}, Open: []NodeVersion{}, CloseEdges: []string{}, OpenEdges: []Edge{},
		Membership: []Membership{}, Handover: []Handover{}}
	change.openWanted(decisions)
	if err := change.leaveUnwanted(current.dropped(wanted), current.Heirs); err != nil {
		return GraphChange{}, err
	}
	needed, err := dependencies(decisions, nodeOf, change.Handover)
	if err != nil {
		return GraphChange{}, err
	}
	change.linkDependencies(current.Edges, needed, newID)
	change.recordMembership(current.Nodes, decisions)
	return change, nil
}

// action is how one wanted resource gets its node.
type action int

const (
	create action = iota // nobody has it: a new node, owned by this intent
	reuse                // this intent owns it already
	share                // another intent owns it; this one only consumes it
)

// decision is what Diff decided for one wanted resource.
type decision struct {
	resource core.Rendered
	action   action
	nodeID   string
	existing NodeVersion // what the node is now; zero for create
	desired  NodeVersion // what it should be
}

func (d decision) role() string {
	if d.action == share {
		return Consumer
	}
	return Owner
}

// decide picks a node for every wanted resource. Identity makes this safe to
// repeat: the same resource finds the same node on every compile.
func decide(current Current, wanted []core.Rendered, newID func() string) []decision {
	decisions := make([]decision, 0, len(wanted))
	for _, r := range wanted {
		d := decision{resource: r}
		used, isUsed := current.nodeFor(r)
		other, isShareable := current.Shareable[r.Name]
		switch {
		case isUsed && used.Role == Owner:
			d.action, d.nodeID, d.existing = reuse, used.NodeID, used.NodeVersion
		case isUsed:
			d.action, d.nodeID, d.existing = share, used.NodeID, used.NodeVersion
		case isShareable && r.Shared:
			d.action, d.nodeID, d.existing = share, other.NodeID, other
		default:
			d.action, d.nodeID = create, newID()
		}
		decisions = append(decisions, d)
	}
	return decisions
}

// setDesired fills in each node's desired state. It runs once every resource
// has its node, because references between resources are bound to node ids.
func setDesired(decisions []decision, nodeOf map[string]string) error {
	for i := range decisions {
		d := &decisions[i]
		desired, err := desiredNode(d.resource, d.nodeID, nodeOf)
		if err != nil {
			return err
		}
		d.desired = desired
	}
	return nil
}

// desiredNode is the node a resource asks for, with its references to other
// resources bound to the nodes that back them.
func desiredNode(r core.Rendered, nodeID string, nodeOf map[string]string) (NodeVersion, error) {
	n := NodeVersion{
		NodeID: nodeID, Provider: r.Provider, Type: r.Type, Kind: r.Kind,
		Target: r.Target, Identity: r.Identity,
	}
	for _, part := range []struct {
		from map[string]any
		to   *map[string]any
	}{{r.Properties, &n.Properties}, {r.Tags, &n.Tags}, {r.Dimensions, &n.Dimensions}} {
		bound, err := core.BindRefs(part.from, nodeOf)
		if err != nil {
			return NodeVersion{}, fmt.Errorf("resource %s: %w", r.Name, err)
		}
		*part.to, _ = bound.(map[string]any)
	}
	return n, nil
}

// openWanted opens a version of every node to create or update. A shared node
// is its owner's: a consumer never writes it.
func (c *GraphChange) openWanted(decisions []decision) {
	for _, d := range decisions {
		switch {
		case d.action == create:
			c.Open = append(c.Open, d.desired)
		case d.action == reuse && !sameNode(d.existing, d.desired):
			c.Close = append(c.Close, d.nodeID)
			c.Open = append(c.Open, d.desired)
		}
	}
}

// leaveUnwanted closes the nodes the intent dropped. One that others still
// use goes to its heir instead, and can't be left without one.
func (c *GraphChange) leaveUnwanted(dropped []LiveNode, heirs map[string]Handover) error {
	for _, n := range dropped {
		if !n.usedByOthers() {
			c.Close = append(c.Close, n.NodeID)
			continue
		}
		heir, found := heirs[n.NodeID]
		if !found {
			return ErrInUse
		}
		c.Handover = append(c.Handover, heir)
	}
	slices.Sort(c.Close)
	return nil
}

// link says the node from depends on the node to.
type link struct{ from, to string }

// dependencies lists the links of every node this change is responsible for:
// those the intent owns, and those it hands over, which depend on what their
// new owner says.
func dependencies(decisions []decision, nodeOf map[string]string, handovers []Handover) ([]link, error) {
	var needed []link
	for _, d := range decisions {
		if d.role() != Owner {
			continue
		}
		dependsOn, err := nodesOf(d.resource.DependsOn, nodeOf)
		if err != nil {
			return nil, fmt.Errorf("resource %s: %w", d.resource.Name, err)
		}
		for _, to := range dependsOn {
			needed = append(needed, link{d.nodeID, to})
		}
	}
	for _, h := range handovers {
		for _, to := range h.DependsOn {
			needed = append(needed, link{h.NodeID, to})
		}
	}
	return needed, nil
}

// linkDependencies makes the DAG: one edge for each link needed. Edges no
// longer needed are closed.
func (c *GraphChange) linkDependencies(edges []Edge, needed []link, newID func() string) {
	unneeded := make(map[link]string, len(edges)) // edge ids, until found needed
	for _, e := range edges {
		unneeded[link{e.FromNodeID, e.ToNodeID}] = e.EdgeID
	}

	linked := map[link]bool{}
	for _, l := range needed {
		if linked[l] {
			continue
		}
		linked[l] = true
		if _, exists := unneeded[l]; exists {
			delete(unneeded, l)
			continue
		}
		c.OpenEdges = append(c.OpenEdges, Edge{EdgeID: newID(), FromNodeID: l.from, ToNodeID: l.to})
	}
	c.CloseEdges = slices.AppendSeq(c.CloseEdges, maps.Values(unneeded))

	slices.Sort(c.CloseEdges)
	slices.SortFunc(c.OpenEdges, func(a, b Edge) int {
		return strings.Compare(a.FromNodeID+a.ToNodeID, b.FromNodeID+b.ToNodeID)
	})
}

// recordMembership lists which node backs each resource, and in which role.
func (c *GraphChange) recordMembership(nodes []LiveNode, decisions []decision) {
	before := make(map[Membership]bool, len(nodes))
	for _, n := range nodes {
		before[Membership{ResourceName: n.ResourceName, NodeID: n.NodeID, Role: n.Role}] = true
	}
	after := make(map[Membership]bool, len(decisions))
	for _, d := range decisions {
		m := Membership{ResourceName: d.resource.Name, NodeID: d.nodeID, Role: d.role()}
		c.Membership = append(c.Membership, m)
		after[m] = true
	}
	c.membershipChanged = !maps.Equal(before, after)
}

// nodeByResource maps each resource name to the id of the node that backs it.
func nodeByResource(decisions []decision) map[string]string {
	nodeOf := make(map[string]string, len(decisions))
	for _, d := range decisions {
		nodeOf[d.resource.Name] = d.nodeID
	}
	return nodeOf
}

// nodesOf returns the ids of the nodes that back these resources.
func nodesOf(resources []string, nodeOf map[string]string) ([]string, error) {
	var nodes []string
	for _, name := range resources {
		id, ok := nodeOf[name]
		if !ok {
			return nil, fmt.Errorf("depends on unknown resource %q", name)
		}
		nodes = append(nodes, id)
	}
	return nodes, nil
}

// nodeFor returns the node the intent already uses for this resource.
func (c Current) nodeFor(r core.Rendered) (LiveNode, bool) {
	i := slices.IndexFunc(c.Nodes, func(n LiveNode) bool { return n.isFor(r) })
	if i < 0 {
		return LiveNode{}, false
	}
	return c.Nodes[i], true
}

// dropped lists the nodes the intent owns and no longer wants. A node it only
// consumes isn't its to close: leaving it is enough.
func (c Current) dropped(wanted []core.Rendered) []LiveNode {
	var dropped []LiveNode
	for _, n := range c.Nodes {
		if n.Role == Owner && !slices.ContainsFunc(wanted, n.isFor) {
			dropped = append(dropped, n)
		}
	}
	return dropped
}

// isFor is true when the node is the one this resource means: same type, same
// key, same environment. A shared node can be behind another name by now: two
// vars that swap their values swap the resources' nodes. A private one can't,
// as its name is part of its key, so a look at the name is enough.
func (n LiveNode) isFor(r core.Rendered) bool {
	return (n.ResourceName == r.Name || r.Shared) &&
		n.Type == r.Type && core.SameJSON(n.Identity, r.Identity)
}

// usedByOthers is true when the intent isn't alone on the node.
func (n LiveNode) usedByOthers() bool { return n.Members > 1 }

// sameNode is true when nothing about the node needs to change.
func sameNode(a, b NodeVersion) bool {
	return a.sameSettings(b) && sameOrEmpty(a.Dimensions, b.Dimensions)
}

// sameSettings is true when both are the same resource in the cloud.
// Dimensions are only for finding it, and the cloud never sees them.
func (n NodeVersion) sameSettings(other NodeVersion) bool {
	return n.Provider == other.Provider && n.Type == other.Type && n.Kind == other.Kind &&
		core.SameJSON(n.Target, other.Target) && core.SameJSON(n.Identity, other.Identity) &&
		core.SameJSON(n.Properties, other.Properties) && sameOrEmpty(n.Tags, other.Tags)
}

// sameOrEmpty compares two maps as JSON; a missing map is an empty one.
func sameOrEmpty(a, b map[string]any) bool {
	return len(a) == 0 && len(b) == 0 || core.SameJSON(a, b)
}
