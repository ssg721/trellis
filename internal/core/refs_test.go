package core

import (
	"encoding/json"
	"testing"
)

// chain is two resources: policy uses bucket's Arn, whole and inside a string.
func chain() *CompiledTemplate {
	return &CompiledTemplate{
		Roles: map[string]string{"default": "fake"},
		Resources: map[string]CompiledResource{
			"bucket": {Type: "Fake::Bucket", Properties: map[string]any{"Name": "${vars.name}"}},
			"policy": {Type: "Fake::BucketPolicy", Properties: map[string]any{
				"BucketArn":   "${bucket.Arn}",
				"Description": "policy for ${bucket.Arn} (${vars.name})",
			}},
		},
	}
}

func TestRenderConcat(t *testing.T) {
	r, err := Render(chain(), "i", map[string]any{"name": "logs"}, fakeTarget)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(r[1].Properties["Description"])
	if string(got) != `{"$concat":["policy for ",{"$ref":"bucket.Arn"}," (logs)"]}` {
		t.Errorf("concat: %s", got)
	}
}

func TestFillRefs(t *testing.T) {
	props := map[string]any{
		"BucketArn":   map[string]any{RefKey: map[string]any{"node": "n1", "output": "Arn"}},
		"Description": map[string]any{ConcatKey: []any{"policy for ", map[string]any{RefKey: map[string]any{"node": "n1", "output": "Arn"}}, "!"}},
		"Plain":       []any{json.Number("1"), "x"},
	}
	outs := map[string]map[string]any{"n1": {"Arn": "arn:1"}}
	lookup := func(node, out string) (any, bool) { v, ok := outs[node][out]; return v, ok }
	got, inputs, err := FillRefs(props, lookup)
	if err != nil {
		t.Fatal(err)
	}
	m := got.(map[string]any)
	if m["BucketArn"] != "arn:1" || m["Description"] != "policy for arn:1!" || inputs["n1.Arn"] != "arn:1" || len(inputs) != 1 {
		t.Errorf("filled %v inputs %v", got, inputs)
	}
	if ids := RefNodes(props); len(ids) != 1 || ids[0] != "n1" {
		t.Errorf("RefNodes %v", ids)
	}
	if _, _, err := FillRefs(map[string]any{"X": map[string]any{RefKey: map[string]any{"node": "n9", "output": "Arn"}}}, lookup); err == nil {
		t.Error("a missing output must be an error")
	}
}
