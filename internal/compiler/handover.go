package compiler

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/ssg721/trellis/internal/compiler/plan"
	"github.com/ssg721/trellis/internal/core"
	"github.com/ssg721/trellis/internal/store"
)

// heirs finds who owns each of these nodes next, by node id. Their owner is
// leaving them and others still use them. A node nobody can own is left out:
// plan.Diff then refuses the change.
//
// Most compiles leave nothing to others, and ask Postgres nothing here.
func (c *Compiler) heirs(ctx context.Context, graphID int64, leaving []plan.NodeVersion) (map[string]plan.Handover, error) {
	s := succession{compiler: c, graphID: graphID, candidates: map[uuid.UUID]*plan.Heir{}}
	heirs := make(map[string]plan.Handover, len(leaving))
	for _, node := range leaving {
		heir, err := s.heirOf(ctx, node)
		if err != nil {
			return nil, err
		}
		if heir != nil {
			heirs[node.NodeID] = *heir
		}
	}
	return heirs, nil
}

// succession finds new owners for the shared nodes one intent leaves. What an
// owner can be is up to plan.Heir; this only finds the candidates.
type succession struct {
	compiler *Compiler
	graphID  int64
	// Nodes shared together, such as a bucket and its policy, have the same
	// consumers, so each is read once. Nil for one that can't own anything.
	candidates map[uuid.UUID]*plan.Heir
}

// heirOf returns the first consumer, in the order they joined, that can own
// the node. Nil if none can.
func (s succession) heirOf(ctx context.Context, node plan.NodeVersion) (*plan.Handover, error) {
	nodeID, err := uuid.Parse(node.NodeID)
	if err != nil {
		return nil, err
	}
	consumers, err := s.compiler.q.ConsumersOf(ctx, store.ConsumersOfParams{GraphID: s.graphID, NodeID: nodeID})
	if err != nil {
		return nil, err
	}
	for _, row := range consumers {
		candidate, err := s.candidate(ctx, row)
		if err != nil {
			return nil, err
		}
		if candidate == nil {
			continue
		}
		handover, ok := candidate.TakeOver(node)
		if !ok {
			continue
		}
		loops, err := s.wouldLoop(ctx, nodeID, handover.DependsOn)
		if err != nil {
			return nil, err
		}
		if !loops {
			return &handover, nil
		}
	}
	return nil, nil
}

// candidate reads what a consumer has and wants. Nil if it couldn't be
// compiled today, for example because its team may no longer use the target:
// such an intent mustn't be made responsible for a node.
func (s succession) candidate(ctx context.Context, row store.TrellisIntent) (*plan.Heir, error) {
	if known, ok := s.candidates[row.ID]; ok {
		return known, nil
	}
	in, err := readIntent(row)
	if err != nil {
		return nil, err
	}
	tmpl, err := s.compiler.template(ctx, in.definition, in.version)
	if err != nil {
		return nil, err
	}
	wanted, err := s.compiler.wanted(ctx, in, tmpl)
	var refused *core.CompileError
	if errors.As(err, &refused) {
		s.candidates[row.ID] = nil
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	nodes, err := s.compiler.liveNodes(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	heir := &plan.Heir{IntentID: row.ID.String(), Generation: row.Generation, Nodes: nodes, Wanted: wanted.resources}
	s.candidates[row.ID] = heir
	return heir, nil
}

// wouldLoop reports whether a node would depend on itself, if it depended on
// these. Templates can disagree on the order of two shared resources; then
// each would wait for the other forever.
func (s succession) wouldLoop(ctx context.Context, node uuid.UUID, dependsOn []string) (bool, error) {
	if len(dependsOn) == 0 {
		return false, nil
	}
	ids := make([]uuid.UUID, len(dependsOn))
	for i, d := range dependsOn {
		id, err := uuid.Parse(d)
		if err != nil {
			return false, err
		}
		ids[i] = id
	}
	return s.compiler.q.DependsOnNode(ctx, store.DependsOnNodeParams{GraphID: s.graphID, NodeIds: ids, NodeID: node})
}
