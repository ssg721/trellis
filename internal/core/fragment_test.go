package core

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func placementFragment(t *testing.T) Fragments {
	t.Helper()
	src, err := os.ReadFile("../../test/intents/fragments/org-placement@1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return Fragments{"org/placement@1": src}
}

func TestImportPlacementFragment(t *testing.T) {
	src, err := os.ReadFile("../../test/intents/s3-buckets.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, pub, err := LoadTemplate("s3-buckets.yaml", src, placementFragment(t))
	if err != nil {
		t.Fatal(err)
	}
	var contract struct{ Vars map[string]any }
	_ = json.Unmarshal(pub[0].Contract, &contract)
	props := contract.Vars["properties"].(map[string]any)
	for _, v := range []string{"environment", "domain", "service", "placement_overrides", "buckets", "log_bucket", "log_retention_days"} {
		if props[v] == nil {
			t.Errorf("contract lacks var %s", v)
		}
	}
	fd := props["domain"].(map[string]any)
	if fd[KeyImmutable] != true || fd[KeyDimension] != true {
		t.Errorf("domain: %v", fd)
	}
	// Overrides are keyed by this template's roles only.
	po := props["placement_overrides"].(map[string]any)
	enum, _ := json.Marshal(po["propertyNames"])
	if string(enum) != `{"enum":["data","logs"]}` {
		t.Errorf("overrides keys: %s", enum)
	}
	ct, err := ParseCompiledTemplate(pub[0].Template)
	if err != nil {
		t.Fatal(err)
	}
	if ct.Placement == nil || ct.Placement.Resolver != "org/placement-resolver@1" || ct.Placement.Overrides != "placement_overrides" ||
		strings.Join(ct.Placement.Vars, ",") != "environment,domain,service" {
		t.Errorf("placement: %+v", ct.Placement)
	}
	if d, _ := ct.ResourceDefaults["dimensions"].(map[string]any); d["domain"] != "${vars.domain}" {
		t.Errorf("resource defaults from the fragment: %v", ct.ResourceDefaults)
	}

	// An override for a role the template doesn't have is refused by the contract.
	c, err := NewContract(pub[0].Contract)
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]any{"environment": "env", "domain": "d", "service": "s", "log_bucket": "team-logs",
		"buckets":             map[string]any{"ledger": map[string]any{"retention_days": json.Number("30")}},
		"placement_overrides": map[string]any{"db": map[string]any{"domain": "e"}}}
	if errs := c.Validate(vars); len(errs) == 0 {
		t.Error("an override for an unknown role must be refused")
	}
	vars["placement_overrides"] = map[string]any{"logs": map[string]any{"domain": "e"}}
	if errs := c.Validate(vars); len(errs) != 0 {
		t.Errorf("a valid override: %v", errs)
	}

	// Editing the fragment changes the published version's hash.
	frags := placementFragment(t)
	frags["org/placement@1"] = []byte(strings.Replace(string(frags["org/placement@1"]), "Service name", "Service", 1))
	_, pub2, _ := LoadTemplate("s3-buckets.yaml", src, frags)
	if pub2[0].ContentHash == pub[0].ContentHash {
		t.Error("a fragment change must change the hash of versions that import it")
	}
}

func TestImportProblems(t *testing.T) {
	base := `
schema: trellis/template@1
name: x
owners: [p]
graph_type: g
imports: [IMPORTS]
versions:
  1:
    status: active
    roles: { default: fake }
    vars: { VAR: { type: string } }
    resources: { a: { type: T } }
`
	cases := map[string]struct{ imports, v, want string }{
		"missing fragment": {"org/nope@1", "x", "no fragment org/nope@1"},
		"unpinned":         {"org/placement", "x", "must be a pinned fragment"},
		"var clash":        {"org/placement@1", "environment", "also defined by org/placement@1"},
		"two placements":   {"org/placement@1, org/other@1", "x", "two imported fragments bind placement"},
	}
	frags := placementFragment(t)
	frags["org/other@1"] = []byte(strings.Replace(strings.Replace(string(frags["org/placement@1"]), "name: org/placement", "name: org/other", 1),
		"environment", "environment2", -1))
	for name, c := range cases {
		src := strings.NewReplacer("IMPORTS", c.imports, "VAR", c.v).Replace(base)
		_, _, err := LoadTemplate(name, []byte(src), frags)
		var te *TemplateError
		if !errors.As(err, &te) || !strings.Contains(strings.Join(te.Problems, "\n"), c.want) {
			t.Errorf("%s: want %q, got %v", name, c.want, err)
		}
	}
}
