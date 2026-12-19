package core

import (
	"errors"
	"strings"
	"testing"
)

const compiledTemplate = `
schema: trellis/template@1
name: c
owners: [platform]
graph_type: g
versions:
  1:
    status: active
    compiler: c@1
    roles: { data: aws, logs: aws }
    vars:
      names: { type: array, items: { type: string } }
      days: { type: integer, default: 7 }
    outputs:
      arns: { type: object }
`

func compiledVersion(t *testing.T) *CompiledTemplate {
	t.Helper()
	_, pub, err := LoadTemplate("c.yaml", []byte(compiledTemplate), nil)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := ParseCompiledTemplate(pub[0].Template)
	if err != nil {
		t.Fatal(err)
	}
	return ct
}

// A compiled version publishes its contract; its resources come later.
func TestPublishCompiledVersion(t *testing.T) {
	_, pub, err := LoadTemplate("c.yaml", []byte(compiledTemplate), nil)
	if err != nil {
		t.Fatal(err)
	}
	ct := compiledVersion(t)
	if ct.Compiler != "c@1" || strings.Join(ct.Vars, ",") != "days,names" || len(ct.Resources) != 0 {
		t.Errorf("compiled: %+v", ct)
	}
	c, err := NewContract(pub[0].Contract)
	if err != nil {
		t.Fatal(err)
	}
	if o, _ := c.OutputsSchema["properties"].(map[string]any)["arns"].(map[string]any); o["type"] != "object" {
		t.Errorf("output schema: %v", c.OutputsSchema)
	}

	for name, c := range map[string]struct{ replace, with, want string }{
		"bad compiler name": {"compiler: c@1", "compiler: C", "must name a compiler and its version"},
		"output not schema": {"arns: { type: object }", `arns: "${a.Arn}"`, "output is a JSON Schema"},
		"bad output schema": {"arns: { type: object }", "arns: { type: 3 }", "not a valid JSON Schema"},
	} {
		src := strings.Replace(compiledTemplate, c.replace, c.with, 1)
		_, _, err := LoadTemplate(name, []byte(src), nil)
		var te *TemplateError
		if !errors.As(err, &te) || !strings.Contains(strings.Join(te.Problems, "\n"), c.want) {
			t.Errorf("%s: want %q, got %v", name, c.want, err)
		}
	}
	// A compiled version names its resources at compile time: no renames.
	v2 := strings.Replace(compiledTemplate, "    status: active", "    status: deprecated", 1) + `
  2:
    status: active
    compiler: c@2
    roles: { data: aws }
    migrations: [{ from: 1, rename: { a: b } }]
`
	_, _, err = LoadTemplate("v2", []byte(v2), nil)
	if err == nil || !strings.Contains(err.Error(), "renames can't be checked") {
		t.Errorf("a rename in a compiled version: %v", err)
	}
}

// A version that names a compiler may list resources and output
// expressions too: they are checked as any listed template's,
// kept in the catalog for the compiler to start from, and the outputs are
// typed as a listed template's, not declared as schemas.
func TestPublishCompiledVersionThatListsResources(t *testing.T) {
	const src = `
schema: trellis/template@1
name: m
owners: [platform]
graph_type: g
versions:
  1:
    status: active
    compiler: m@1
    roles: { default: aws }
    vars:
      name: { type: string }
    resources:
      bucket: { type: AWS::S3::Bucket, properties: { BucketName: "${vars.name}" } }
    outputs:
      name: "${vars.name}"
      arn: "${bucket.Arn}"
`
	_, pub, err := LoadTemplate("m.yaml", []byte(src), nil)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := ParseCompiledTemplate(pub[0].Template)
	if err != nil {
		t.Fatal(err)
	}
	if ct.Compiler != "m@1" || len(ct.Resources) != 1 || ct.Outputs["arn"] != "${bucket.Arn}" || strings.Join(ct.Vars, ",") != "name" {
		t.Errorf("compiled: %+v", ct)
	}
	c, err := NewContract(pub[0].Contract)
	if err != nil {
		t.Fatal(err)
	}
	if o, _ := c.OutputsSchema["properties"].(map[string]any)["name"].(map[string]any); o["type"] != "string" {
		t.Errorf("an output that is exactly one var takes its type: %v", c.OutputsSchema)
	}

	for name, c := range map[string]struct{ replace, with, want string }{
		"unknown role":     {"type: AWS::S3::Bucket,", "type: AWS::S3::Bucket, role: dns,", `unknown role "dns"`},
		"unknown resource": {`"${bucket.Arn}"`, `"${gone.Arn}"`, `unknown namespace or resource "gone"`},
	} {
		_, _, err := LoadTemplate(name, []byte(strings.Replace(src, c.replace, c.with, 1)), nil)
		var te *TemplateError
		if !errors.As(err, &te) || !strings.Contains(strings.Join(te.Problems, "\n"), c.want) {
			t.Errorf("%s: want %q, got %v", name, c.want, err)
		}
	}
}

// Expand fills a compiled version, after the checks a template's own
// resources get; numbers come out as JSON numbers, as from a stored template.
func TestExpand(t *testing.T) {
	ct := compiledVersion(t)
	good := Compiled{
		Resources: map[string]CompiledResource{
			"logs":  {Type: "AWS::S3::Bucket", Role: "logs", Share: map[string]any{"key": map[string]any{"n": "${vars.days}"}}},
			"b_one": {Type: "AWS::S3::Bucket", Role: "data", Properties: map[string]any{"Days": 7, "Log": "${logs.Arn}/x"}},
		},
		Outputs: map[string]any{"arns": map[string]any{"one": "${b_one.Arn}"}},
	}
	out, err := Expand(ct, good)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Resources) != 2 || out.Resources["b_one"].Properties["Days"] != jsonNumber("7") || ct.Resources != nil {
		t.Errorf("expanded: %+v (the published version must stay untouched: %v)", out.Resources, ct.Resources)
	}
	r, err := Render(out, "i", map[string]any{"days": jsonNumber("7")}, Resolved{
		"data": {Provider: "aws", Target: map[string]any{"account": "1"}}, "logs": {Provider: "aws", Target: map[string]any{"account": "2"}}})
	if err != nil || len(r) != 2 || !r[1].Shared || r[1].Target["account"] != "2" {
		t.Fatalf("render: %+v %v", r, err)
	}

	cases := map[string]struct {
		change func(*Compiled)
		want   string
	}{
		"unknown role": {func(c *Compiled) { c.Resources["x"] = CompiledResource{Type: "T", Role: "dns"} }, `unknown role "dns"`},
		"unknown var": {func(c *Compiled) {
			c.Resources["x"] = CompiledResource{Type: "T", Role: "data", Properties: map[string]any{"A": "${vars.nope}"}}
		}, `unknown var "nope"`},
		"unknown resource": {func(c *Compiled) {
			c.Resources["x"] = CompiledResource{Type: "T", Role: "data", Properties: map[string]any{"A": "${gone.Arn}"}}
		}, `unknown namespace or resource "gone"`},
		"bad name": {func(c *Compiled) { c.Resources["Bad-Name"] = CompiledResource{Type: "T", Role: "data"} }, "resource names are lowercase"},
		"no type":  {func(c *Compiled) { c.Resources["x"] = CompiledResource{Role: "data"} }, "type: is required"},
		"share on output": {func(c *Compiled) {
			c.Resources["x"] = CompiledResource{Type: "T", Role: "data", Share: map[string]any{"key": map[string]any{"k": "${logs.Arn}"}}}
		}, "share key can only use vars and resolved"},
		"cycle": {func(c *Compiled) {
			c.Resources["x"] = CompiledResource{Type: "T", Role: "data", Properties: map[string]any{"A": "${y.Id}"}}
			c.Resources["y"] = CompiledResource{Type: "T", Role: "data", Properties: map[string]any{"A": "${x.Id}"}}
		}, "dependency cycle"},
		"missing output":    {func(c *Compiled) { c.Outputs = map[string]any{} }, `no value for the declared output "arns"`},
		"undeclared output": {func(c *Compiled) { c.Outputs["extra"] = "x" }, `"extra" is not a declared output`},
		"no resources":      {func(c *Compiled) { c.Resources = nil }, "at least one resource is required"},
	}
	for name, c := range cases {
		made := Compiled{Resources: map[string]CompiledResource{}, Outputs: map[string]any{}}
		for k, v := range good.Resources {
			made.Resources[k] = v
		}
		for k, v := range good.Outputs {
			made.Outputs[k] = v
		}
		c.change(&made)
		_, err := Expand(ct, made)
		var ce *CompileError
		if !errors.As(err, &ce) || ce.Class != OutcomeInvalid || ce.Code != "COMPILER_OUTPUT_INVALID" || !strings.Contains(ce.Message, c.want) {
			t.Errorf("%s: want invalid COMPILER_OUTPUT_INVALID naming %q, got %v", name, c.want, err)
		}
	}
}

func jsonNumber(s string) any { v, _ := DecodeJSON([]byte(s)); return v }
