package compiler

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/ssg721/trellis/internal/compiler/plan"
	"github.com/ssg721/trellis/internal/core"
	"github.com/ssg721/trellis/internal/store"
)

// current reads the part of the graph that matters to one intent: the nodes
// and edges it has, and the nodes of other intents it could share.
func (c *Compiler) current(ctx context.Context, in intent, graphID int64, wanted []core.Rendered) (plan.Current, error) {
	nodes, err := c.liveNodes(ctx, in.id)
	if err != nil {
		return plan.Current{}, err
	}
	edges, err := c.liveEdges(ctx, in.id)
	if err != nil {
		return plan.Current{}, err
	}
	shareable, err := c.shareable(ctx, graphID, wanted, nodes)
	if err != nil {
		return plan.Current{}, err
	}
	return plan.Current{Nodes: nodes, Edges: edges, Shareable: shareable}, nil
}

func (c *Compiler) liveNodes(ctx context.Context, id uuid.UUID) ([]plan.LiveNode, error) {
	rows, err := c.q.LiveNodesForIntent(ctx, id)
	if err != nil {
		return nil, err
	}
	nodes := make([]plan.LiveNode, 0, len(rows))
	for _, r := range rows {
		n, err := nodeVersion(r.NodeID, r.Provider, r.Type, r.Kind, r.Target, r.Identity, r.Properties, r.Tags, r.Dimensions)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, plan.LiveNode{ResourceName: r.ResourceName, Role: r.Role, Members: int(r.Members), NodeVersion: n})
	}
	return nodes, nil
}

func (c *Compiler) liveEdges(ctx context.Context, id uuid.UUID) ([]plan.Edge, error) {
	rows, err := c.q.LiveEdgesForIntent(ctx, id)
	if err != nil {
		return nil, err
	}
	edges := make([]plan.Edge, 0, len(rows))
	for _, e := range rows {
		edges = append(edges, plan.Edge{EdgeID: e.EdgeID.String(), FromNodeID: e.FromNodeID.String(), ToNodeID: e.ToNodeID.String()})
	}
	return edges, nil
}

// shareable finds, for each wanted resource its template marks share, the
// live node that already has its identity. One query, however many there are.
// Nodes the intent already uses are left out.
func (c *Compiler) shareable(ctx context.Context, graphID int64, wanted []core.Rendered, mine []plan.LiveNode) (map[string]plan.NodeVersion, error) {
	type lookup struct {
		ResourceName string          `json:"resource_name"`
		Type         string          `json:"type"`
		Identity     json.RawMessage `json:"identity"`
	}
	var lookups []lookup
	for _, r := range wanted {
		if !r.Shared {
			continue
		}
		identity, err := core.EncodeJSON(r.Identity)
		if err != nil {
			return nil, err
		}
		lookups = append(lookups, lookup{ResourceName: r.Name, Type: r.Type, Identity: identity})
	}
	if len(lookups) == 0 {
		return nil, nil
	}
	body, err := json.Marshal(lookups)
	if err != nil {
		return nil, err
	}
	rows, err := c.q.LiveNodesByIdentity(ctx, store.LiveNodesByIdentityParams{Wanted: body, GraphID: graphID})
	if err != nil {
		return nil, err
	}

	used := make(map[string]bool, len(mine))
	for _, n := range mine {
		used[n.NodeID] = true
	}
	found := make(map[string]plan.NodeVersion, len(rows))
	for _, r := range rows {
		if used[r.NodeID.String()] {
			continue
		}
		n, err := nodeVersion(r.NodeID, r.Provider, r.Type, r.Kind, r.Target, r.Identity, r.Properties, r.Tags, r.Dimensions)
		if err != nil {
			return nil, err
		}
		found[r.ResourceName] = n
	}
	return found, nil
}

// nodeVersion reads a node row, numbers kept exact.
func nodeVersion(id uuid.UUID, provider, typ, kind string, target, identity, properties, tags, dimensions json.RawMessage) (plan.NodeVersion, error) {
	n := plan.NodeVersion{NodeID: id.String(), Provider: provider, Type: typ, Kind: kind}
	for _, column := range []struct {
		raw json.RawMessage
		to  *map[string]any
	}{{target, &n.Target}, {identity, &n.Identity}, {properties, &n.Properties}, {tags, &n.Tags}, {dimensions, &n.Dimensions}} {
		v, err := core.DecodeJSON(column.raw)
		if err != nil {
			return plan.NodeVersion{}, err
		}
		*column.to, _ = v.(map[string]any)
	}
	return n, nil
}
