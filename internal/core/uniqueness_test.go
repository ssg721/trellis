package core

import (
	"strings"
	"testing"
)

func TestIdempotencyKey(t *testing.T) {
	c, err := NewContract([]byte(`{"vars":{"type":"object","x-idempotency-keys":["account","endpoint_type","orgId"]},"outputs":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	key, err := c.IdempotencyKey([]byte(`{"team":"payments","vars":{"account":"111111111111","region":"us-east-1","endpoint_type":"interface","orgId":"org-1"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(key) != `{"account":"111111111111","endpoint_type":"interface","orgId":"org-1"}` {
		t.Fatalf("unexpected key: %s", key)
	}
	other, err := c.IdempotencyKey([]byte(`{"team":"billing","vars":{"account":"111111111111","region":"us-west-2","endpoint_type":"interface","orgId":"org-1"}}`))
	if err != nil || string(other) != string(key) {
		t.Fatalf("region and team changed key: %s %v", other, err)
	}
	if _, err := c.IdempotencyKey([]byte(`{"vars":{"account":"111111111111"}}`)); err == nil {
		t.Fatal("missing key accepted")
	}
	if key, err := (&Contract{}).IdempotencyKey([]byte(`{}`)); err != nil || key != nil {
		t.Fatalf("legacy contract: %s %v", key, err)
	}
}

func TestTemplateIdempotencyValidation(t *testing.T) {
	const src = `schema: trellis/template@1
name: example
owners: [platform]
graph_type: aws
versions:
  1:
    status: active
    roles: { default: aws }
    idempotency_keys: [orgId]
    vars:
      orgId: { type: string, immutable: true }
    resources:
      bucket: { type: 'AWS::S3::Bucket' }
`
	if _, _, err := LoadTemplate("example.yaml", []byte(src), nil); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Replace(src, "[orgId]", "[missing]", 1),
		strings.Replace(src, "[orgId]", "[orgId, orgId]", 1),
		strings.Replace(src, "immutable: true", "immutable: false", 1),
		strings.Replace(src, "immutable: true", "immutable: true, secret: true", 1),
		strings.Replace(src, "immutable: true", "immutable: true, default: x", 1),
	} {
		if _, _, err := LoadTemplate("example.yaml", []byte(invalid), nil); err == nil {
			t.Fatalf("accepted invalid declaration: %s", invalid)
		}
	}
}
