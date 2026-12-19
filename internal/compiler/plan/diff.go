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
// differs (SHARED_RESOURCE_CONFLICT) and to remove one that other intents
// still use (RESOURCE_IN_USE).
func Diff(current Current, wanted []core.Rendered, newID func() string) (GraphChange, error) {
	decisions := decide(current, wanted, newID)
	nodeOf := nodeByResource(decisions)
	if err := setDesired(decisions, nodeOf); err != nil {
		return GraphChange{}, err
	}
	if err := checkSharing(decisions); err != nil {
		return GraphChange{}, err
	}

	change := GraphChange{Close: []string{}, Open: []NodeVersion{}, CloseEdges: []string{}, OpenEdges: []Edge{}, Membership: []Membership{}}
	change.openWanted(decisions)
	if err := change.closeUnused(current.Nodes, nodeOf); err != nil {
		return GraphChange{}, err
	}
	if err := change.linkDependencies(current.Edges, decisions, nodeOf, newID); err != nil {
		return GraphChange{}, err
	}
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
	mine := make(map[string]LiveNode, len(current.Nodes))
	for _, n := range current.Nodes {
		mine[n.ResourceName] = n
	}

	decisions := make([]decision, 0, len(wanted))
	for _, r := range wanted {
		d := decision{resource: r}
		used, isUsed := mine[r.Name]
		other, isShareable := current.Shareable[r.Name]
		switch {
		case isUsed && used.hasIdentityOf(r) && used.Role == Owner:
			d.action, d.nodeID, d.existing = reuse, used.NodeID, used.NodeVersion
		case isUsed && used.hasIdentityOf(r):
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
		r := d.resource
		d.desired = NodeVersion{
			NodeID: d.nodeID, Provider: r.Provider, Type: r.Type, Kind: r.Kind,
			Target: r.Target, Identity: r.Identity,
		}
		for _, part := range []struct {
			from map[string]any
			to   *map[string]any
		}{{r.Properties, &d.desired.Properties}, {r.Tags, &d.desired.Tags}, {r.Dimensions, &d.desired.Dimensions}} {
			bound, err := core.BindRefs(part.from, nodeOf)
			if err != nil {
				return fmt.Errorf("resource %s: %w", r.Name, err)
			}
			*part.to, _ = bound.(map[string]any)
		}
	}
	return nil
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

// closeUnused closes every node the intent owns and no longer wants. A node
// it only consumes stays, for its owner. One that others consume can't go.
func (c *GraphChange) closeUnused(nodes []LiveNode, nodeOf map[string]string) error {
	for _, n := range nodes {
		if nodeOf[n.ResourceName] == n.NodeID || n.Role != Owner {
			continue
		}
		if n.Members > 1 {
			return ErrInUse
		}
		c.Close = append(c.Close, n.NodeID)
	}
	slices.Sort(c.Close)
	return nil
}

// linkDependencies makes the DAG: one edge from each node the intent owns to
// every node it depends on. Edges no longer needed are closed.
func (c *GraphChange) linkDependencies(edges []Edge, decisions []decision, nodeOf map[string]string, newID func() string) error {
	type link struct{ from, to string }
	unneeded := make(map[link]string, len(edges)) // edge ids, until found needed
	for _, e := range edges {
		unneeded[link{e.FromNodeID, e.ToNodeID}] = e.EdgeID
	}

	linked := map[link]bool{}
	for _, d := range decisions {
		if d.role() != Owner {
			continue
		}
		for _, dependency := range d.resource.DependsOn {
			to, ok := nodeOf[dependency]
			if !ok {
				return fmt.Errorf("resource %s depends on unknown resource %q", d.resource.Name, dependency)
			}
			l := link{d.nodeID, to}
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
	}
	c.CloseEdges = slices.AppendSeq(c.CloseEdges, maps.Values(unneeded))

	slices.Sort(c.CloseEdges)
	slices.SortFunc(c.OpenEdges, func(a, b Edge) int {
		return strings.Compare(a.FromNodeID+a.ToNodeID, b.FromNodeID+b.ToNodeID)
	})
	return nil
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

// hasIdentityOf is true when the node is the one this resource means: same
// type, same key, same environment.
func (n LiveNode) hasIdentityOf(r core.Rendered) bool {
	return n.Type == r.Type && core.SameJSON(n.Identity, r.Identity)
}

// sameNode is true when nothing about the node needs to change.
func sameNode(a, b NodeVersion) bool {
	return a.Provider == b.Provider && a.Type == b.Type && a.Kind == b.Kind &&
		core.SameJSON(a.Target, b.Target) && core.SameJSON(a.Identity, b.Identity) &&
		core.SameJSON(a.Properties, b.Properties) &&
		sameOrEmpty(a.Tags, b.Tags) && sameOrEmpty(a.Dimensions, b.Dimensions)
}

// sameOrEmpty compares two maps as JSON; a missing map is an empty one.
func sameOrEmpty(a, b map[string]any) bool {
	return len(a) == 0 && len(b) == 0 || core.SameJSON(a, b)
}
