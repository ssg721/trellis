package core

import (
	"errors"
	"testing"
)

// net is a template with a shared network and a private app that uses it.
func netTemplate() *CompiledTemplate {
	return &CompiledTemplate{
		Roles: map[string]string{"default": "fake"},
		Resources: map[string]CompiledResource{
			"network": {Type: "Fake::Network", Share: map[string]any{"key": map[string]any{"name": "${vars.network}"}},
				Properties: map[string]any{"Cidr": "${vars.cidr}", "Name": "${vars.network}"}},
			"app": {Type: "Fake::App", Properties: map[string]any{"NetworkId": "${network.Id}", "Name": "${vars.app}"}},
		},
	}
}

func renderNet(t *testing.T, intent, app, cidr string) []Rendered {
	t.Helper()
	r, err := Render(netTemplate(), intent, map[string]any{"network": "core", "cidr": cidr, "app": app}, fakeTarget)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestShareIdentity(t *testing.T) {
	a := renderNet(t, "intent-a", "a", "10.0.0.0/16")
	b := renderNet(t, "intent-b", "b", "10.0.0.0/16")
	// app (private) differs per intent; network (shared) is the same identity.
	if SameJSON(a[0].Identity, b[0].Identity) {
		t.Error("private resources of two intents must have different identities")
	}
	if !SameJSON(a[1].Identity, b[1].Identity) || !a[1].Shared {
		t.Errorf("shared identities differ: %v vs %v", a[1].Identity, b[1].Identity)
	}
	if p := a[1].Provenance["properties.Cidr"]; len(p) != 1 || p[0] != "cidr" {
		t.Errorf("provenance %v", a[1].Provenance)
	}
}

func TestShareKeyChecks(t *testing.T) {
	src := `
schema: trellis/template@1
name: bad-share
owners: [p]
graph_type: g
versions:
  1:
    status: active
    roles: { default: fake }
    vars: { x: { type: string } }
    resources:
      a: { type: T, properties: { P: "${vars.x}" } }
      b: { type: T, share: { key: { k: "${a.Id}" } } }
      c: { type: T, share: { name: x } }
`
	_, _, err := LoadTemplate("bad.yaml", []byte(src), nil)
	var te *TemplateError
	if !errors.As(err, &te) || len(te.Problems) != 2 {
		t.Fatalf("want 2 problems, got %v", err)
	}
}
