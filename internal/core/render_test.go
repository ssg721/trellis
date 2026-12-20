package core

import (
	"encoding/json"
	"os"
	"testing"
)

func bucketV2(t *testing.T) *CompiledTemplate {
	t.Helper()
	src, err := os.ReadFile("../../test/intents/s3-bucket.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, pub, err := LoadTemplate("s3-bucket.yaml", src, nil)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := ParseCompiledTemplate(pub[1].Template)
	if err != nil {
		t.Fatal(err)
	}
	return ct
}

var fakeTarget = Resolved{"default": {Provider: "fake", Target: map[string]any{"account": "000000000000", "region": "local"}}}

func bucketVars() map[string]any {
	return map[string]any{"retention_days": json.Number("30"), "data_classification": "internal", "kms_key": "vault:k"}
}

func TestRender(t *testing.T) {
	r, err := Render(bucketV2(t), "intent-1", bucketVars(), fakeTarget)
	if err != nil {
		t.Fatal(err)
	}
	if len(r) != 1 {
		t.Fatalf("%d resources", len(r))
	}
	b := r[0]
	if b.Name != "bucket" || b.Provider != "fake" || b.Type != "AWS::S3::Bucket" || b.Kind != "managed" {
		t.Errorf("%+v", b)
	}
	// A value that is exactly one reference keeps its type, at any depth.
	rule := b.Properties["LifecycleConfiguration"].(map[string]any)["Rules"].([]any)[0].(map[string]any)
	sse := b.Properties["BucketEncryption"].(map[string]any)["ServerSideEncryptionConfiguration"].([]any)[0].(map[string]any)
	if rule["ExpirationInDays"] != json.Number("30") || sse["ServerSideEncryptionByDefault"].(map[string]any)["KMSMasterKeyID"] != "vault:k" {
		t.Errorf("properties %v", b.Properties)
	}
	if b.Dimensions["data_classification"] != "internal" || b.Tags["data-classification"] != "internal" {
		t.Errorf("dimensions %v", b.Dimensions)
	}
	key := b.Identity["key"].(map[string]any)
	if key["intent"] != "intent-1" || key["resource"] != "bucket" || b.Identity["target"] == nil {
		t.Errorf("identity %v", b.Identity)
	}
}

func TestRenderInterpolationAndDeferredRefs(t *testing.T) {
	ct := &CompiledTemplate{
		Roles: map[string]string{"default": "fake"},
		Resources: map[string]CompiledResource{
			"a": {Type: "Fake::A", Properties: map[string]any{
				"Name":   "${vars.service}-config-${resolved.default.region}",
				"Ports":  "${vars.ports}",
				"Nested": map[string]any{"List": []any{"${vars.service}", json.Number("1")}},
			}},
			"b": {Type: "Fake::B", Properties: map[string]any{"Parent": "${a.Arn}"}},
		},
	}
	vars := map[string]any{"service": "ledger", "ports": []any{"443", "8443"}}
	r, err := Render(ct, "i", vars, fakeTarget)
	if err != nil {
		t.Fatal(err)
	}
	a, b := r[0], r[1]
	if a.Properties["Name"] != "ledger-config-local" {
		t.Errorf("interpolation: %v", a.Properties["Name"])
	}
	if ports, ok := a.Properties["Ports"].([]any); !ok || len(ports) != 2 {
		t.Errorf("an exact reference must keep the array: %#v", a.Properties["Ports"])
	}
	if ref := b.Properties["Parent"].(map[string]any); ref[RefKey] != "a.Arn" || len(b.DependsOn) != 1 || b.DependsOn[0] != "a" {
		t.Errorf("deferred ref: %v deps %v", b.Properties, b.DependsOn)
	}
}

func TestRenderOutputs(t *testing.T) {
	outs, err := RenderOutputs(map[string]any{"bucket_arn": "${bucket.Arn}", "label": "arn=${bucket.Arn}"},
		nil, map[string]map[string]any{"bucket": {"Arn": "arn:fake:1"}})
	if err != nil || outs["bucket_arn"] != "arn:fake:1" || outs["label"] != "arn=arn:fake:1" {
		t.Errorf("%v %v", outs, err)
	}
	// Objects and lists are filled at any depth.
	outs, err = RenderOutputs(map[string]any{"arns": map[string]any{"a": "${bucket.Arn}", "all": []any{"${bucket.Arn}", 3}}},
		nil, map[string]map[string]any{"bucket": {"Arn": "arn:fake:1"}})
	if b, _ := json.Marshal(outs); err != nil || string(b) != `{"arns":{"a":"arn:fake:1","all":["arn:fake:1",3]}}` {
		t.Errorf("nested outputs: %s %v", b, err)
	}
	if _, err := RenderOutputs(map[string]any{"x": "${bucket.Missing}"}, nil, map[string]map[string]any{"bucket": {}}); err == nil {
		t.Error("a missing output must be an error")
	}
}

// Dimensions include final tags after defaults and overrides, without aliasing
// the tag map. Explicit dimensions remain authoritative on a collision.
func TestTagsBecomeResourceDimensions(t *testing.T) {
	ct := bucketV2(t)
	ct.ResourceDefaults = map[string]any{
		"tags": map[string]any{"tenant": "default-tenant", "orgId": "${vars.orgId}"},
	}
	resource := ct.Resources["bucket"]
	resource.Tags["tenant"] = "${vars.tenant}"
	resource.Tags["endpointType"] = "interface"
	resource.Dimensions["tenant"] = "dimension-tenant"
	ct.Resources["bucket"] = resource
	vars := bucketVars()
	vars["orgId"], vars["tenant"] = "org-1", "tag-tenant"
	rendered, err := Render(ct, "intent-1", vars, fakeTarget)
	if err != nil {
		t.Fatal(err)
	}
	got := rendered[0]
	for key, want := range map[string]any{"orgId": "org-1", "endpointType": "interface", "tenant": "dimension-tenant", "data-classification": "internal", "data_classification": "internal"} {
		if got.Dimensions[key] != want {
			t.Errorf("dimension %s = %v, want %v", key, got.Dimensions[key], want)
		}
	}
	if got.Tags["tenant"] != "tag-tenant" {
		t.Fatal("dimension changed the AWS tag")
	}
	got.Dimensions["orgId"] = "changed"
	if got.Tags["orgId"] != "org-1" {
		t.Fatal("dimensions alias tags")
	}
}
