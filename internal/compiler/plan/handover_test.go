package plan

import (
	"errors"
	"testing"

	"github.com/ssg721/trellis/internal/core"
)

// shareNet returns the graph after a made a network and b joined it: what a
// sees of it, and b as a possible heir.
func shareNet(t *testing.T) (a Current, b Heir) {
	t.Helper()
	ids := []string{"app-a", "network", "edge-a", "app-b", "edge-b"}
	newID := func() string { id := ids[0]; ids = ids[1:]; return id }

	made, err := Diff(Current{}, renderNet(t, "a", "a", "10.0.0.0/16"), newID)
	if err != nil {
		t.Fatal(err)
	}
	app, network := roundTrip(t, made.Open[0]), roundTrip(t, made.Open[1])
	wanted := renderNet(t, "b", "b", "10.0.0.0/16")
	joined, err := Diff(Current{Shareable: map[string]NodeVersion{"network": network}}, wanted, newID)
	if err != nil {
		t.Fatal(err)
	}
	a = Current{Edges: made.OpenEdges, Nodes: []LiveNode{
		{ResourceName: "app", Role: Owner, Members: 1, NodeVersion: app},
		{ResourceName: "network", Role: Owner, Members: 2, NodeVersion: network},
	}}
	b = Heir{IntentID: "b", Generation: 1, Wanted: wanted, Nodes: []LiveNode{
		{ResourceName: "app", Role: Owner, Members: 1, NodeVersion: roundTrip(t, joined.Open[0])},
		{ResourceName: "network", Role: Consumer, Members: 2, NodeVersion: network},
	}}
	return a, b
}

// The owner goes: its own app closes, and the network goes to b.
func TestDiffHandsOver(t *testing.T) {
	a, b := shareNet(t)
	leaving := a.Leaving(nil)
	if len(leaving) != 1 || leaving[0].NodeID != "network" {
		t.Fatalf("leaving: %+v", leaving)
	}
	if kept := a.Leaving(renderNet(t, "a", "a", "10.0.0.0/16")); len(kept) != 0 {
		t.Errorf("an owner that stays leaves nothing: %+v", kept)
	}
	handover, ok := b.TakeOver(leaving[0])
	if !ok || handover.IntentID != "b" || handover.Generation != 1 {
		t.Fatalf("take over: %+v %v", handover, ok)
	}

	a.Heirs = map[string]Handover{"network": handover}
	gone, err := Diff(a, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(gone.Close) != 1 || gone.Close[0] != "app-a" || len(gone.Handover) != 1 || len(gone.Membership) != 0 {
		t.Errorf("change: %+v", gone)
	}
	if len(gone.CloseEdges) != 1 || len(gone.OpenEdges) != 0 {
		t.Errorf("only the app's edge goes: %+v", gone)
	}

	// Without an heir it can't go.
	a.Heirs = nil
	if _, err := Diff(a, nil, nil); !errors.Is(err, ErrInUse) {
		t.Errorf("no heir: %v", err)
	}
}

// What the network needs is what its new owner's template says: the edges the
// two have in common stay, and the others are swapped.
func TestHandoverMovesDependencies(t *testing.T) {
	a, b := shareNet(t)
	a.Edges = append(a.Edges,
		Edge{EdgeID: "common", FromNodeID: "network", ToNodeID: "shared-zone"},
		Edge{EdgeID: "old", FromNodeID: "network", ToNodeID: "permit-a"})
	a.Heirs = map[string]Handover{"network": {NodeID: "network", IntentID: b.IntentID, DependsOn: []string{"shared-zone", "permit-b"}}}
	gone, err := Diff(a, nil, func() string { return "new" })
	if err != nil {
		t.Fatal(err)
	}
	if len(gone.CloseEdges) != 2 || gone.CloseEdges[1] != "old" {
		t.Errorf("close the app's edge and the one to a's permit: %v", gone.CloseEdges)
	}
	if len(gone.OpenEdges) != 1 || gone.OpenEdges[0] != (Edge{EdgeID: "new", FromNodeID: "network", ToNodeID: "permit-b"}) {
		t.Errorf("open one to b's permit: %+v", gone.OpenEdges)
	}
}

func TestTakeOver(t *testing.T) {
	a, _ := shareNet(t)
	network := a.Nodes[1].NodeVersion

	for name, c := range map[string]struct {
		change func(h *Heir)
		want   bool
	}{
		"same settings":       {func(*Heir) {}, true},
		"other dimensions":    {func(h *Heir) { h.Wanted[1].Dimensions = map[string]any{"service": "b"} }, true},
		"other settings":      {func(h *Heir) { h.Wanted = renderNet(t, "b", "b", "10.9.0.0/16") }, false},
		"other tags":          {func(h *Heir) { h.Wanted[1].Tags = map[string]any{"Name": "b"} }, false},
		"another provider":    {func(h *Heir) { h.Wanted[1].Provider = "aws" }, false},
		"doesn't use it":      {func(h *Heir) { h.Nodes = h.Nodes[:1] }, false},
		"lacks what it needs": {func(h *Heir) { h.Wanted[1].DependsOn = []string{"nowhere"} }, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, heir := shareNet(t)
			c.change(&heir)
			if _, ok := heir.TakeOver(network); ok != c.want {
				t.Errorf("can take over: %v, want %v", ok, c.want)
			}
		})
	}
}

// Two shared resources that swap names keep their nodes.
func TestSharedNodesAreFoundByIdentity(t *testing.T) {
	a, _ := shareNet(t)
	wanted := renderNet(t, "a", "a", "10.0.0.0/16")[1:]
	wanted[0].Name = "renamed"
	change, err := Diff(Current{Nodes: a.Nodes[1:]}, wanted, nil)
	if err != nil || len(change.Open) != 0 || len(change.Close) != 0 || len(change.Membership) != 1 || change.Empty() {
		t.Errorf("only the name changes: %+v %v", change, err)
	}
}

func TestSharedOnce(t *testing.T) {
	wanted := renderNet(t, "a", "a", "10.0.0.0/16")
	again := wanted[1]
	again.Name = "backup"
	_, err := Diff(Current{}, append(wanted, again), func() string { return "n" })
	var ce *core.CompileError
	if !errors.As(err, &ce) || ce.Code != "SHARED_RESOURCE_CONFLICT" || len(ce.Details) != 1 || ce.Details[0].Field != "vars.network" {
		t.Errorf("the same shared resource twice: %v %+v", err, ce)
	}
}
