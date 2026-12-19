package core

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestLoadS3Bucket(t *testing.T) {
	src, err := os.ReadFile("../../test/intents/s3-bucket.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, pub, err := LoadTemplate("s3-bucket.yaml", src, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(pub) != 2 || pub[0].Status != "deprecated" || pub[1].Status != "active" {
		t.Fatalf("published %+v", pub)
	}
	var contract struct{ Vars, Outputs map[string]any }
	if err := json.Unmarshal(pub[1].Contract, &contract); err != nil {
		t.Fatal(err)
	}
	props := contract.Vars["properties"].(map[string]any)
	kms := props["kms_key"].(map[string]any)
	if kms["pattern"] != SecretPattern || kms[KeySecret] != true {
		t.Errorf("secret var: %v", kms)
	}
	if dc := props["data_classification"].(map[string]any); dc["default"] != "internal" || dc[KeyDimension] != true {
		t.Errorf("data_classification: %v", dc)
	}
	if req := contract.Vars["required"].([]any); len(req) != 2 || req[0] != "kms_key" || req[1] != "retention_days" {
		t.Errorf("required: %v", req)
	}
	if c, err := NewContract(pub[1].Contract); err != nil || len(c.Secrets()) != 1 {
		t.Errorf("contract doesn't compile: %v", err)
	}
	if strings.Contains(string(pub[1].Template), "status") {
		t.Errorf("the compiled template must not hold the status: %s", pub[1].Template)
	}
	if len(pub[1].ContentHash) != 64 || pub[0].ContentHash == pub[1].ContentHash {
		t.Errorf("content hashes: %s %s", pub[0].ContentHash, pub[1].ContentHash)
	}

	// The hash depends on the content, not on the status, the owners or the layout.
	moved := strings.NewReplacer("status: deprecated", "status: retired", "owners: [platform]", "owners: [platform, storage]").Replace(string(src))
	_, pub2, err := LoadTemplate("x", []byte("# a new comment\n"+moved), nil)
	if err != nil {
		t.Fatal(err)
	}
	if pub2[0].ContentHash != pub[0].ContentHash || pub2[0].Status != "retired" {
		t.Errorf("hash changed with status or owners: %s vs %s", pub2[0].ContentHash, pub[0].ContentHash)
	}
	edited := strings.Replace(string(src), "minimum: 1, title", "minimum: 2, title", 1)
	_, pub3, _ := LoadTemplate("x", []byte(edited), nil)
	if pub3[0].ContentHash == pub[0].ContentHash {
		t.Error("editing version 1's vars must change its hash")
	}
	edited = strings.Replace(string(src), "ExpirationInDays", "NoncurrentVersionExpirationInDays", 1)
	_, pub4, _ := LoadTemplate("x", []byte(edited), nil)
	if pub4[0].ContentHash == pub[0].ContentHash || pub4[1].ContentHash != pub[1].ContentHash {
		t.Error("editing version 1's resources must change its hash, and only its hash")
	}
}

const brokenTemplate = `
schema: trellis/template@1
name: broken
owners: [platform]
graph_type: demo
versions:
  1:
    status: active
    roles: { default: fake }
    vars:
      size: { type: integer, minimum: 10, default: 3 }
      tier: { type: string }
    resources:
      a:
        type: Fake::A
        properties:
          X: "${vars.nope}"
          Y: "${b.Out}"
          Z: "${env.region}"
      b:
        type: Fake::B
        role: consumer
        properties:
          W: "${a.Out}"
    outputs:
      arn: "${missing.Arn}"
`

func TestLoadBrokenTemplateNamesEveryProblem(t *testing.T) {
	_, _, err := LoadTemplate("broken.yaml", []byte(brokenTemplate), nil)
	var te *TemplateError
	if !errors.As(err, &te) {
		t.Fatalf("want a TemplateError, got %v", err)
	}
	want := []string{
		`unknown var "nope"`,                           // unknown var
		`unknown namespace or resource "env"`,          // unknown namespace
		`unknown role "consumer"`,                      // unknown role
		`dependency cycle: a -> b -> a`,                // cycle
		`default doesn't satisfy the var's own schema`, // default fails its schema
		`unknown namespace or resource "missing"`,      // output points at an unknown resource
	}
	all := strings.Join(te.Problems, "\n")
	for _, w := range want {
		if !strings.Contains(all, w) {
			t.Errorf("missing problem %q in:\n%s", w, all)
		}
	}
	t.Logf("%v", err)
}

func TestLoadTemplateRefusesUnknownKeysAndBadTop(t *testing.T) {
	cases := map[string]string{
		"unknown key":       "schema: trellis/template@1\nname: x\nowners: [a]\ngraph_type: g\nresourcez: {}\n",
		"old format":        "schema: trellis/intent@0\nname: x\nowners: [a]\ngraph_type: g\nversions: {1: {status: active, roles: {default: f}, resources: {a: {type: T}}}}\n",
		"latest not active": "schema: trellis/template@1\nname: x\nowners: [a]\ngraph_type: g\nversions: {1: {status: deprecated, roles: {default: f}, resources: {a: {type: T}}}}\n",
		"imports":           "schema: trellis/template@1\nname: x\nowners: [a]\ngraph_type: g\nimports: [org/placement@1]\nversions: {1: {status: active, roles: {default: f}, resources: {a: {type: T}}}}\n",
	}
	for name, src := range cases {
		if _, _, err := LoadTemplate(name, []byte(src), nil); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestParseRefs(t *testing.T) {
	refs, exact, err := ParseRefs("${vars.ports}")
	if err != nil || !exact || refs[0].Namespace != "vars" || refs[0].Path[0] != "ports" {
		t.Errorf("exact: %v %v %v", refs, exact, err)
	}
	refs, exact, err = ParseRefs("${vars.service}-config-${resolved.source.region}")
	if err != nil || exact || len(refs) != 2 || refs[1].Namespace != "resolved" {
		t.Errorf("interpolated: %v %v %v", refs, exact, err)
	}
	for _, bad := range []string{"${vars}", "${vars.a", "${vars.a b}", "${intent:x.y}"} {
		if _, _, err := ParseRefs(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}
