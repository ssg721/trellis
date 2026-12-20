package plan

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/ssg721/trellis/internal/core"
)

var fakeTarget = core.Resolved{"default": {Provider: "fake", Target: map[string]any{"account": "000000000000", "region": "local"}}}

func bucketV2(t *testing.T) *core.CompiledTemplate {
	t.Helper()
	src, err := os.ReadFile("../../../test/intents/s3-bucket.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, pub, err := core.LoadTemplate("s3-bucket.yaml", src, nil)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := core.ParseCompiledTemplate(pub[1].Template)
	if err != nil {
		t.Fatal(err)
	}
	return ct
}

func bucketVars() map[string]any {
	return map[string]any{"retention_days": json.Number("30"), "data_classification": "internal", "kms_key": "vault:k"}
}

// Create, leave alone, update, remove.
func TestDiff(t *testing.T) {
	ct := bucketV2(t)
	n := 0
	newID := func() string { n++; return fmt.Sprintf("node-%d", n) }
	r1, _ := core.Render(ct, "i", bucketVars(), fakeTarget)

	// First compile: one new node, owned.
	c, _ := Diff(Current{}, r1, newID)
	if c.Empty() || len(c.Open) != 1 || len(c.Close) != 0 || c.Open[0].NodeID != "node-1" || c.Membership[0].Role != Owner {
		t.Fatalf("first: %+v", c)
	}

	// The same intent again, as the graph returns it (JSON round trip): nothing.
	live := []LiveNode{{ResourceName: "bucket", Role: Owner, NodeVersion: roundTrip(t, c.Open[0])}}
	if c2, _ := Diff(Current{Nodes: live}, r1, newID); !c2.Empty() {
		t.Fatalf("unchanged intent must give an empty change: %+v", c2)
	}

	// A changed var: close and reopen the same node.
	v := bucketVars()
	v["retention_days"] = json.Number("31")
	r3, _ := core.Render(ct, "i", v, fakeTarget)
	c3, _ := Diff(Current{Nodes: live}, r3, newID)
	if c3.Empty() || len(c3.Close) != 1 || c3.Close[0] != "node-1" || c3.Open[0].NodeID != "node-1" {
		t.Fatalf("changed: %+v", c3)
	}

	// A resource the template dropped: closed.
	c4, _ := Diff(Current{Nodes: live}, nil, newID)
	if len(c4.Close) != 1 || len(c4.Open) != 0 || c4.Empty() {
		t.Fatalf("removed: %+v", c4)
	}
}

// chain is two resources: policy uses bucket's Arn, whole and inside a string.
func chain() *core.CompiledTemplate {
	return &core.CompiledTemplate{
		Roles: map[string]string{"default": "fake"},
		Resources: map[string]core.CompiledResource{
			"bucket": {Type: "Fake::Bucket", Properties: map[string]any{"Name": "${vars.name}"}},
			"policy": {Type: "Fake::BucketPolicy", Properties: map[string]any{
				"BucketArn":   "${bucket.Arn}",
				"Description": "policy for ${bucket.Arn} (${vars.name})",
			}},
		},
	}
}

func TestDependencies(t *testing.T) {
	n := 0
	newID := func() string { n++; return fmt.Sprintf("n%d", n) }
	r, _ := core.Render(chain(), "i", map[string]any{"name": "logs"}, fakeTarget)
	c, err := Diff(Current{}, r, newID)
	if err != nil {
		t.Fatal(err)
	}
	// bucket is n1, policy n2; one edge from policy to bucket.
	if len(c.OpenEdges) != 1 || c.OpenEdges[0].FromNodeID != "n2" || c.OpenEdges[0].ToNodeID != "n1" {
		t.Fatalf("edges %+v", c.OpenEdges)
	}
	got, _ := json.Marshal(c.Open[1].Properties["BucketArn"])
	if string(got) != `{"$ref":{"node":"n1","output":"Arn"}}` {
		t.Errorf("binding: %s", got)
	}

	// Recompiling with the same nodes and edges changes nothing.
	live := []LiveNode{
		{ResourceName: "bucket", Role: Owner, NodeVersion: roundTrip(t, c.Open[0])},
		{ResourceName: "policy", Role: Owner, NodeVersion: roundTrip(t, c.Open[1])},
	}
	again, err := Diff(Current{Nodes: live, Edges: c.OpenEdges}, r, newID)
	if err != nil || !again.Empty() {
		t.Fatalf("unchanged: %+v %v", again, err)
	}

	// Without the dependency, the edge closes.
	r[1].DependsOn = nil
	r[1].Properties = map[string]any{}
	dropped, _ := Diff(Current{Nodes: live, Edges: c.OpenEdges}, r, newID)
	if len(dropped.CloseEdges) != 1 || dropped.CloseEdges[0] != c.OpenEdges[0].EdgeID {
		t.Errorf("close edge: %+v", dropped)
	}
}

// net is a template with a shared network and a private app that uses it.
func netTemplate() *core.CompiledTemplate {
	return &core.CompiledTemplate{
		Roles: map[string]string{"default": "fake"},
		Resources: map[string]core.CompiledResource{
			"network": {Type: "Fake::Network", Share: map[string]any{"key": map[string]any{"name": "${vars.network}"}},
				Properties: map[string]any{"Cidr": "${vars.cidr}", "Name": "${vars.network}"}},
			"app": {Type: "Fake::App", Properties: map[string]any{"NetworkId": "${network.Id}", "Name": "${vars.app}"}},
		},
	}
}

func renderNet(t *testing.T, intent, app, cidr string) []core.Rendered {
	t.Helper()
	r, err := core.Render(netTemplate(), intent, map[string]any{"network": "core", "cidr": cidr, "app": app}, fakeTarget)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSharing(t *testing.T) {
	n := 0
	newID := func() string { n++; return fmt.Sprintf("n%d", n) }

	// Owner: creates both nodes.
	owner, err := Diff(Current{}, renderNet(t, "a", "a", "10.0.0.0/16"), newID)
	if err != nil || len(owner.Open) != 2 {
		t.Fatalf("owner: %+v %v", owner, err)
	}
	network := owner.Open[1] // sorted by name: app, network
	shared := map[string]NodeVersion{"network": roundTrip(t, network)}

	// Consumer, same config: attaches, opens only its own app.
	c, err := Diff(Current{Shareable: shared}, renderNet(t, "b", "b", "10.0.0.0/16"), newID)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Open) != 1 || c.Open[0].Type != "Fake::App" {
		t.Fatalf("consumer opens %+v", c.Open)
	}
	roles := map[string]string{}
	for _, m := range c.Membership {
		roles[m.ResourceName] = m.Role + "@" + m.NodeID
	}
	if roles["network"] != "consumer@"+network.NodeID {
		t.Errorf("membership %v", roles)
	}
	// Its app's reference binds to the shared node; its edge goes to it.
	if len(c.OpenEdges) != 1 || c.OpenEdges[0].ToNodeID != network.NodeID {
		t.Errorf("edges %+v", c.OpenEdges)
	}

	// Consumer, different config: refused, naming the var.
	_, err = Diff(Current{Shareable: shared}, renderNet(t, "c", "c", "10.9.0.0/16"), newID)
	var ce *core.CompileError
	if !errors.As(err, &ce) || ce.Code != "SHARED_RESOURCE_CONFLICT" || ce.Class != core.OutcomeInvalid ||
		len(ce.Details) != 1 || ce.Details[0].Field != "vars.cidr" {
		t.Fatalf("conflict: %v %+v", err, ce)
	}

	// The owner can't drop the shared network while a consumer uses it and
	// nobody was found to take it over.
	live := []LiveNode{
		{ResourceName: "app", Role: Owner, Members: 1, NodeVersion: roundTrip(t, owner.Open[0])},
		{ResourceName: "network", Role: Owner, Members: 2, NodeVersion: network},
	}
	_, err = Diff(Current{Nodes: live}, nil, newID)
	if !errors.As(err, &ce) || ce.Code != "RESOURCE_IN_USE" || ce.Class != core.OutcomeActionRequired {
		t.Fatalf("in use: %v", err)
	}
	// Nor re-key it.
	rekeyed := renderNet(t, "a", "a", "10.0.0.0/16")
	rekeyed[1].Identity = map[string]any{"key": map[string]any{"share": map[string]any{"name": "other"}}, "target": fakeTarget["default"].Target}
	if _, err = Diff(Current{Nodes: live}, rekeyed, newID); !errors.As(err, &ce) || ce.Code != "RESOURCE_IN_USE" {
		t.Fatalf("re-key: %v", err)
	}

	// A consumer leaving closes only its own nodes.
	consumerLive := []LiveNode{
		{ResourceName: "app", Role: Owner, Members: 1, NodeVersion: roundTrip(t, c.Open[0])},
		{ResourceName: "network", Role: Consumer, Members: 2, NodeVersion: network},
	}
	gone, err := Diff(Current{Nodes: consumerLive}, nil, newID)
	if err != nil || len(gone.Close) != 1 || gone.Close[0] != c.Open[0].NodeID || len(gone.Membership) != 0 {
		t.Fatalf("consumer leaves: %+v %v", gone, err)
	}
	// Once alone, the owner can.
	live[1].Members = 1
	if all, err := Diff(Current{Nodes: live}, nil, newID); err != nil || len(all.Close) != 2 {
		t.Fatalf("owner alone: %+v %v", all, err)
	}
}

func roundTrip(t *testing.T, nv NodeVersion) NodeVersion {
	t.Helper()
	b, err := json.Marshal(nv)
	if err != nil {
		t.Fatal(err)
	}
	var out NodeVersion
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// A resource whose identity changes is a different resource: the old node
// closes and a new one opens.
func TestNewIdentityIsANewNode(t *testing.T) {
	n := 0
	newID := func() string { n++; return fmt.Sprintf("n%d", n) }
	before := renderNet(t, "a", "a", "10.0.0.0/16")
	c, err := Diff(Current{}, before, newID)
	if err != nil {
		t.Fatal(err)
	}
	live := []LiveNode{
		{ResourceName: "app", Role: Owner, Members: 1, NodeVersion: roundTrip(t, c.Open[0])},
		{ResourceName: "network", Role: Owner, Members: 1, NodeVersion: roundTrip(t, c.Open[1])},
	}
	oldNetwork := c.Open[1].NodeID

	moved := renderNet(t, "a", "a", "10.0.0.0/16")
	moved[1].Identity = map[string]any{"key": map[string]any{"share": map[string]any{"name": "other"}}, "target": moved[1].Target}
	c, err = Diff(Current{Nodes: live, Edges: c.OpenEdges}, moved, newID)
	if err != nil {
		t.Fatal(err)
	}
	// app is updated too: its reference now points at the new network.
	if len(c.Open) != 2 || c.Open[1].NodeID == oldNetwork || len(c.Close) != 2 || len(c.OpenEdges) != 1 || len(c.CloseEdges) != 1 {
		t.Errorf("re-keyed network: %+v", c)
	}
}

// Dimensions, such as which service asked, differ between the intents that
// share a node. They are no conflict, and a consumer never writes the node.
func TestConsumerNeverWritesTheNode(t *testing.T) {
	n := 0
	newID := func() string { n++; return fmt.Sprintf("n%d", n) }
	owner, err := Diff(Current{}, renderNet(t, "a", "a", "10.0.0.0/16"), newID)
	if err != nil {
		t.Fatal(err)
	}
	network := roundTrip(t, owner.Open[1])

	wanted := renderNet(t, "b", "b", "10.0.0.0/16")
	wanted[1].Dimensions = map[string]any{"service": "b"}
	joined, err := Diff(Current{Shareable: map[string]NodeVersion{"network": network}}, wanted, newID)
	if err != nil {
		t.Fatal(err)
	}
	if len(joined.Open) != 1 || joined.Open[0].NodeID == network.NodeID || len(joined.Close) != 0 {
		t.Errorf("joining must leave the network alone: open %+v close %v", joined.Open, joined.Close)
	}

	live := []LiveNode{
		{ResourceName: "app", Role: Owner, Members: 1, NodeVersion: roundTrip(t, joined.Open[0])},
		{ResourceName: "network", Role: Consumer, Members: 2, NodeVersion: network},
	}
	again, err := Diff(Current{Nodes: live, Edges: joined.OpenEdges}, wanted, newID)
	if err != nil || !again.Empty() {
		t.Errorf("compiling a consumer again must change nothing: %+v %v", again, err)
	}
}
