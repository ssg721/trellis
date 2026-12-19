package intenttype_test

import (
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/ssg721/trellis/internal/compiler/intenttype"
	"github.com/ssg721/trellis/internal/core"
	"github.com/ssg721/trellis/test/intents/s3buckets"
)

var compilers = intenttype.Registry{"s3-buckets@1": s3buckets.V1{}}

// load publishes a template from test/intents and returns one version, as
// the compiler reads it from the catalog.
func load(t *testing.T, file string, version int) *core.CompiledTemplate {
	t.Helper()
	src, err := os.ReadFile("../../../test/intents/" + file)
	if err != nil {
		t.Fatal(err)
	}
	frag, err := os.ReadFile("../../../test/intents/fragments/org-placement@1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, pub, err := core.LoadTemplate(file, src, core.Fragments{"org/placement@1": frag})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pub {
		if int(p.Version) == version {
			ct, err := core.ParseCompiledTemplate(p.Template)
			if err != nil {
				t.Fatal(err)
			}
			return ct
		}
	}
	t.Fatalf("%s has no version %d", file, version)
	return nil
}

func vars(t *testing.T, s string) map[string]any {
	t.Helper()
	v, err := core.DecodeJSON([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

func names(t *core.CompiledTemplate) string {
	var out []string
	for n := range t.Resources {
		out = append(out, n)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

const twoBuckets = `{"environment":"env","domain":"payments","service":"ledger","placement_overrides":{},
  "log_bucket":"payments-logs","log_retention_days":90,
  "buckets":{"invoices":{"retention_days":30},"audit-trail":{"retention_days":365,"versioning":false}}}`

// The default compiler returns a template's own resources, untouched.
func TestDefaultCompiler(t *testing.T) {
	ct := load(t, "s3-bucket.yaml", 2)
	out, err := compilers.Compile(ct, vars(t, `{"retention_days":30,"data_classification":"internal","kms_key":"vault:k"}`))
	if err != nil || out != ct {
		t.Fatalf("default compiler: %v (same template: %t)", err, out == ct)
	}
}

// s3-buckets@1: one bucket per entry, a shared log bucket and its policy.
func TestS3Buckets(t *testing.T) {
	ct := load(t, "s3-buckets.yaml", 1)
	out, err := compilers.Compile(ct, vars(t, twoBuckets))
	if err != nil {
		t.Fatal(err)
	}
	if got := names(out); got != "bucket_audit_trail,bucket_invoices,logs,logs_policy" {
		t.Fatalf("resources: %s", got)
	}
	inv := out.Resources["bucket_invoices"]
	if inv.Role != "data" || inv.Properties["BucketName"] != "${vars.service}-invoices-${resolved.data.region}" {
		t.Errorf("invoices: %+v", inv)
	}
	audit := out.Resources["bucket_audit_trail"].Properties
	if audit["VersioningConfiguration"].(map[string]any)["Status"] != "Suspended" ||
		inv.Properties["VersioningConfiguration"].(map[string]any)["Status"] != "Enabled" {
		t.Errorf("versioning: %v / %v", audit["VersioningConfiguration"], inv.Properties["VersioningConfiguration"])
	}
	rule := audit["LifecycleConfiguration"].(map[string]any)["Rules"].([]any)[0].(map[string]any)
	if rule["ExpirationInDays"] != json.Number("365") {
		t.Errorf("retention: %v", rule)
	}
	if out.Resources["logs"].Share == nil || out.Resources["logs_policy"].Role != "logs" {
		t.Errorf("logs: %+v", out.Resources["logs"])
	}
	arns, _ := out.Outputs["bucket_arns"].(map[string]any)
	if arns["audit-trail"] != "${bucket_audit_trail.Arn}" || out.Outputs["log_bucket_arn"] != "${logs.Arn}" {
		t.Errorf("outputs: %v", out.Outputs)
	}

	// Rendered as any template: targets per role, shared identity, deferred refs.
	resolved := core.Resolved{
		"data": {Provider: "aws", Target: map[string]any{"account": "111111111111", "region": "eu-west-1"}},
		"logs": {Provider: "aws", Target: map[string]any{"account": "222222222222", "region": "eu-west-1"}},
	}
	rendered, err := core.Render(out, "intent-1", vars(t, twoBuckets), resolved)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]core.Rendered{}
	for _, r := range rendered {
		by[r.Name] = r
	}
	if by["bucket_invoices"].Properties["BucketName"] != "ledger-invoices-eu-west-1" || by["bucket_invoices"].Target["account"] != "111111111111" {
		t.Errorf("invoices rendered: %+v", by["bucket_invoices"])
	}
	if !by["logs"].Shared || by["logs"].Target["account"] != "222222222222" || by["logs"].Dimensions["domain"] != "payments" {
		t.Errorf("logs rendered: %+v", by["logs"])
	}
	policy, _ := json.Marshal(by["logs_policy"].Properties["PolicyDocument"])
	if !strings.Contains(string(policy), `{"$concat":[{"$ref":"logs.Arn"},"/*"]}`) {
		t.Errorf("policy: %s", policy)
	}
	if p := by["logs"].Provenance["properties.LifecycleConfiguration"]; strings.Join(p, ",") != "log_retention_days" {
		t.Errorf("the log bucket's settings must name the vars they come from: %v", by["logs"].Provenance)
	}
}

// The same vars always give the same result, and dropping one entry drops
// only its bucket: buckets are keyed by name, not position.
func TestS3BucketsDeterministicAndKeyedByName(t *testing.T) {
	ct := load(t, "s3-buckets.yaml", 1)
	reg := compilers
	first, err := reg.Compile(ct, vars(t, twoBuckets))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := core.EncodeJSON(first)
	for range 20 {
		again, _ := reg.Compile(ct, vars(t, twoBuckets))
		if b, _ := core.EncodeJSON(again); string(b) != string(a) {
			t.Fatalf("two compiles differ:\n%s\n%s", a, b)
		}
	}
	fewer, err := reg.Compile(ct, vars(t, strings.Replace(twoBuckets, `"invoices":{"retention_days":30},`, "", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if got := names(fewer); got != "bucket_audit_trail,logs,logs_policy" {
		t.Fatalf("after dropping invoices: %s", got)
	}
	ab, _ := json.Marshal(first.Resources["bucket_audit_trail"])
	fb, _ := json.Marshal(fewer.Resources["bucket_audit_trail"])
	if string(ab) != string(fb) {
		t.Errorf("the other bucket changed:\n%s\n%s", ab, fb)
	}
}

// resourcesFunc is a compiler that overrides only Resources.
type resourcesFunc struct {
	intenttype.DefaultCompiler
	f func(intenttype.Input) (map[string]core.CompiledResource, error)
}

func (c resourcesFunc) Resources(in intenttype.Input) (map[string]core.CompiledResource, error) {
	return c.f(in)
}

// What a compiler gets wrong fails its intents with a classified error, and
// never the program.
func TestCompilerFailures(t *testing.T) {
	ct := load(t, "s3-buckets.yaml", 1)
	held := &core.CompileError{Class: core.OutcomeInvalid, Code: "TOO_MANY_BUCKETS", Message: "at most 10 buckets"}
	with := func(f func(intenttype.Input) (map[string]core.CompiledResource, error)) intenttype.Registry {
		return intenttype.Registry{"s3-buckets@1": resourcesFunc{f: f}}
	}
	cases := map[string]struct {
		reg         intenttype.Registry
		class, code string
	}{
		"not registered": {intenttype.Registry{}, "action_required", "COMPILER_MISSING"},
		"panics": {with(func(intenttype.Input) (map[string]core.CompiledResource, error) {
			var m map[string]any
			m["x"] = 1
			return nil, nil
		}), "invalid", "COMPILER_FAILED"},
		"plain error": {with(func(intenttype.Input) (map[string]core.CompiledResource, error) {
			return nil, errors.New("boom")
		}), "invalid", "COMPILER_FAILED"},
		"classified error": {with(func(intenttype.Input) (map[string]core.CompiledResource, error) {
			return nil, held
		}), "invalid", "TOO_MANY_BUCKETS"},
		// s3-buckets@1 lists no outputs, only their schemas: a compiler that
		// overrides Resources alone gets the default Outputs, which refuses.
		"outputs not overridden": {with(func(in intenttype.Input) (map[string]core.CompiledResource, error) {
			return map[string]core.CompiledResource{"a": {Type: "T", Role: "data"}}, nil
		}), "invalid", "COMPILER_FAILED"},
		// Nothing overridden on a version that lists no resources.
		"nothing overridden": {intenttype.Registry{"s3-buckets@1": intenttype.DefaultCompiler{}}, "invalid", "COMPILER_FAILED"},
		"bad output":         {intenttype.Registry{"s3-buckets@1": badOutput{}}, "invalid", "COMPILER_OUTPUT_INVALID"},
	}
	for name, c := range cases {
		_, err := c.reg.Compile(ct, vars(t, twoBuckets))
		var ce *core.CompileError
		if !errors.As(err, &ce) || string(ce.Class) != c.class || ce.Code != c.code {
			t.Errorf("%s: want %s/%s, got %v", name, c.class, c.code, err)
		}
	}
	_, err := intenttype.Registry{"s3-buckets@1": intenttype.DefaultCompiler{}}.Compile(ct, vars(t, twoBuckets))
	if err == nil || !strings.Contains(err.Error(), "must override Resources") {
		t.Errorf("the error must say which step to override: %v", err)
	}
}

// badOutput makes a resource in a role the version doesn't have.
type badOutput struct{ intenttype.DefaultCompiler }

func (badOutput) Resources(intenttype.Input) (map[string]core.CompiledResource, error) {
	return map[string]core.CompiledResource{"a": {Type: "T", Role: "dns"}}, nil
}

func (badOutput) Outputs(intenttype.Input, map[string]core.CompiledResource) (map[string]any, error) {
	return map[string]any{"bucket_arns": map[string]any{}, "log_bucket_arn": "${a.Arn}"}, nil
}

// site is a template that lists its resources and names a compiler, so the
// compiler can override one step and keep the rest.
const site = `
schema: trellis/template@1
name: site
owners: [platform]
graph_type: aws
versions:
  1:
    status: active
    compiler: site@1
    roles: { default: aws }
    vars:
      name: { type: string }
      cdn: { type: boolean, default: false }
      cache_seconds: { type: integer, default: 0 }
    resources:
      bucket:
        type: AWS::S3::Bucket
        properties: { BucketName: "${vars.name}" }
      cdn:
        type: AWS::CloudFront::Distribution
        properties: { Origin: "${bucket.DomainName}", DefaultTTL: "${vars.cache_seconds}" }
    outputs:
      bucket_arn: "${bucket.Arn}"
`

func loadSite(t *testing.T) *core.CompiledTemplate {
	t.Helper()
	_, pub, err := core.LoadTemplate("site.yaml", []byte(site), nil)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := core.ParseCompiledTemplate(pub[0].Template)
	if err != nil {
		t.Fatal(err)
	}
	return ct
}

// siteRules overrides only Validate: the listed resources and outputs stay
// the default compiler's.
type siteRules struct{ intenttype.DefaultCompiler }

func (siteRules) Validate(in intenttype.Input) error {
	if in.Vars["cdn"] == false && in.Vars["cache_seconds"] != json.Number("0") {
		return intenttype.InvalidVars("cache_seconds needs cdn", "cache_seconds", "cdn")
	}
	return nil
}

// siteOptionalCDN overrides only Resources, and starts from the default's:
// the CDN only when vars.cdn is set.
type siteOptionalCDN struct{ intenttype.DefaultCompiler }

func (c siteOptionalCDN) Resources(in intenttype.Input) (map[string]core.CompiledResource, error) {
	res, err := c.DefaultCompiler.Resources(in)
	if err != nil {
		return nil, err
	}
	if in.Vars["cdn"] != true {
		delete(res, "cdn")
	}
	return res, nil
}

// An owner overrides one step; every other step is the default's.
func TestOverrideOneStep(t *testing.T) {
	ct := loadSite(t)
	reg := intenttype.Registry{"site@1": siteRules{}}

	out, err := reg.Compile(ct, vars(t, `{"name":"web","cdn":true,"cache_seconds":60}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := names(out); got != "bucket,cdn" || out.Outputs["bucket_arn"] != "${bucket.Arn}" {
		t.Errorf("the default steps must give the listed resources and outputs: %s %v", got, out.Outputs)
	}

	_, err = reg.Compile(ct, vars(t, `{"name":"web","cdn":false,"cache_seconds":60}`))
	var ce *core.CompileError
	if !errors.As(err, &ce) || ce.Code != "INVALID_VARS" || ce.Class != core.OutcomeInvalid ||
		len(ce.Details) != 2 || ce.Details[0].Field != "vars.cache_seconds" {
		t.Errorf("the override must run: %+v", err)
	}
}

// An override can call the default step it replaces, like super, and change
// its result without touching the published version.
func TestOverrideCallsDefault(t *testing.T) {
	ct := loadSite(t)
	reg := intenttype.Registry{"site@1": siteOptionalCDN{}}

	without, err := reg.Compile(ct, vars(t, `{"name":"web","cdn":false,"cache_seconds":0}`))
	if err != nil {
		t.Fatal(err)
	}
	with, err := reg.Compile(ct, vars(t, `{"name":"web","cdn":true,"cache_seconds":0}`))
	if err != nil {
		t.Fatal(err)
	}
	if names(without) != "bucket" || names(with) != "bucket,cdn" {
		t.Errorf("without cdn: %s; with: %s", names(without), names(with))
	}
	if names(ct) != "bucket,cdn" {
		t.Errorf("the published version changed: %s", names(ct))
	}
}
