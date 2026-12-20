package core

import (
	"strings"
	"testing"
)

const lookupTemplate = `
schema: trellis/template@1
name: x
owners: [o]
graph_type: aws
versions:
  1:
    status: active
    roles: { default: aws }
    vars: { name: { type: string } }
    resource_defaults: { tags: { team: platform }, properties: { P: 1 } }
    resources:
      network:
        type: AWS::EC2::Subnet
        lookup: { name_contains: "${vars.name}" }
        EXTRA
      thing:
        type: T
        properties: { Vpc: "${network.VpcId}" }
`

// A lookup carries only what to look for: defaults for made resources, such
// as tags, don't reach it. What uses it depends on it.
func TestLookupRenders(t *testing.T) {
	_, pub, err := LoadTemplate("x.yaml", []byte(strings.Replace(lookupTemplate, "EXTRA", "", 1)), nil)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := ParseCompiledTemplate(pub[0].Template)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Render(ct, "i1", map[string]any{"name": "private"}, Resolved{"default": {Provider: "aws", Target: map[string]any{"account": "1"}}})
	if err != nil {
		t.Fatal(err)
	}
	network, thing := got[0], got[1]
	if props, _ := EncodeJSON(network.Properties); network.Kind != KindLookup || string(props) != `{"name_contains":"private"}` || len(network.Tags) != 0 || len(network.Dimensions) != 0 {
		t.Errorf("lookup: %+v", network)
	}
	if thing.Kind != KindManaged || len(thing.DependsOn) != 1 || thing.Tags["team"] != "platform" || thing.Dimensions["team"] != "platform" {
		t.Errorf("managed: %+v", thing)
	}
}

func TestLookupCantSetAnything(t *testing.T) {
	for _, extra := range []string{"properties: { A: 1 }", "tags: { a: b }", "stateful: true", "share: { key: { a: b } }"} {
		_, _, err := LoadTemplate("x.yaml", []byte(strings.Replace(lookupTemplate, "EXTRA", extra, 1)), nil)
		if err == nil || !strings.Contains(err.Error(), "can't set anything") {
			t.Errorf("%s: %v", extra, err)
		}
	}
	for _, empty := range []string{"{}"} {
		_, _, err := LoadTemplate("x.yaml", []byte(strings.NewReplacer("EXTRA", "", `{ name_contains: "${vars.name}" }`, empty).Replace(lookupTemplate)), nil)
		if err == nil || !strings.Contains(err.Error(), "must say what to look for") {
			t.Errorf("lookup %s: %v", empty, err)
		}
	}
}
