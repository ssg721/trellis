package core

import (
	"encoding/json"
	"testing"
)

func TestNormalizeNumber(t *testing.T) {
	tests := []struct{ in, want string }{
		{"30", "30"},
		{"30.0", "30"},
		{"30.00", "30"},
		{"3e1", "30"},
		{"3E+1", "30"},
		{"300e-1", "30"},
		{"-0.0", "0"},
		{"-0", "0"},
		{"0.000", "0"},
		{"1.50", "1.5"},
		{"1.5", "1.5"},
		{"-1.50", "-1.5"},
		{"0.10", "0.1"},
		{"1e-5", "0.00001"},
		{"12.3456e2", "1234.56"},
		{"12345678901234567890.0", "12345678901234567890"},
		{"123456789012345678901234567890.000000000000000000001", "123456789012345678901234567890.000000000000000000001"},
		{"007", "7"},
	}
	for _, tt := range tests {
		got, err := NormalizeNumber(tt.in)
		if err != nil || got != tt.want {
			t.Errorf("NormalizeNumber(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
		}
	}
	for _, bad := range []string{"1e1001", "1e-1001", "", "abc", "1.2.3", "1e"} {
		if got, err := NormalizeNumber(bad); err == nil {
			t.Errorf("NormalizeNumber(%q) = %q, want an error", bad, got)
		}
	}
}

// demoContract is demo-bucket@2's contract: a default, a secret, a dimension.
func demoContract(t *testing.T) *Contract {
	t.Helper()
	c, err := NewContract([]byte(`{
	  "vars": {
	    "type": "object", "additionalProperties": false,
	    "required": ["retention_days", "kms_key"],
	    "properties": {
	      "retention_days": {"type": "integer", "minimum": 1},
	      "storage_class": {"type": "string", "enum": ["standard", "archive"], "default": "standard", "x-dimension": true},
	      "kms_key": {"type": "string", "pattern": "^vault:", "x-secret": true},
	      "limits": {"type": "object", "default": {"max": 10.0, "list": [1.0, 2.50]}},
	      "labels": {"type": "array"}
	    }
	  },
	  "outputs": {"type": "object"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func prepare(t *testing.T, c *Contract, version int32, vars string) string {
	t.Helper()
	v, err := DecodeJSON([]byte(vars))
	if err != nil {
		t.Fatal(err)
	}
	out, err := Prepare(Envelope{Definition: "demo-bucket", Version: version, Team: "payments", Name: "ledger-logs", Vars: v.(map[string]any)}, c)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestPrepareGivesOneFormPerMeaning(t *testing.T) {
	c := demoContract(t)
	base := prepare(t, c, 2, `{"retention_days": 30, "kms_key": "vault:k"}`)
	same := []struct{ name, vars string }{
		{"default sent explicitly", `{"retention_days": 30, "kms_key": "vault:k", "storage_class": "standard"}`},
		{"30.0", `{"retention_days": 30.0, "kms_key": "vault:k"}`},
		{"30.00", `{"retention_days": 30.00, "kms_key": "vault:k"}`},
		{"3e1", `{"retention_days": 3e1, "kms_key": "vault:k"}`},
		{"key order and spacing", `{ "kms_key" : "vault:k",   "retention_days":30 }`},
		{"object default sent with other number forms", `{"retention_days": 30, "kms_key": "vault:k", "limits": {"list": [1, 2.5], "max": 1e1}}`},
	}
	for _, tt := range same {
		if got := prepare(t, c, 2, tt.vars); got != base {
			t.Errorf("%s:\n got %s\nwant %s", tt.name, got, base)
		}
	}
	want := `{"definition":"demo-bucket","name":"ledger-logs","team":"payments","vars":{"kms_key":"vault:k","limits":{"list":[1,2.5],"max":10},"retention_days":30,"storage_class":"standard"},"version":2}`
	if base != want {
		t.Errorf("stored form:\n got %s\nwant %s", base, want)
	}
}

func TestPrepareKeepsDigitsStringsAndNesting(t *testing.T) {
	c := demoContract(t)
	got := prepare(t, c, 2, `{"retention_days": 12345678901234567890.0, "kms_key": "vault:k",
		"labels": ["30.0", -0.0, {"deep": [1.50, 2e2]}]}`)
	var doc map[string]any
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatal(err)
	}
	want := `{"definition":"demo-bucket","name":"ledger-logs","team":"payments","vars":{"kms_key":"vault:k","labels":["30.0",0,{"deep":[1.5,200]}],"limits":{"list":[1,2.5],"max":10},"retention_days":12345678901234567890,"storage_class":"standard"},"version":2}`
	if got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}

func TestContractValidateNamesVars(t *testing.T) {
	c := demoContract(t)
	tests := []struct {
		name, vars string
		want       []FieldError
	}{
		{"valid", `{"retention_days": 30, "kms_key": "vault:k"}`, nil},
		{"30.0 counts as an integer", `{"retention_days": 30.0, "kms_key": "vault:k"}`, nil},
		{"missing", `{"kms_key": "vault:k"}`, []FieldError{{"vars.retention_days", "is required"}}},
		{"unknown", `{"retention_days": 30, "kms_key": "vault:k", "resources": {}}`, []FieldError{{"vars.resources", "is not allowed"}}},
		{"mistyped", `{"retention_days": "30", "kms_key": "vault:k"}`, []FieldError{{"vars.retention_days", "got string, want integer"}}},
		{"secret not a vault reference", `{"retention_days": 30, "kms_key": "plain"}`, []FieldError{{"vars.kms_key", "'plain' does not match pattern '^vault:'"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, _ := DecodeJSON([]byte(tt.vars))
			got := c.Validate(v)
			if len(got) != len(tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("got %v, want %v", got[i], tt.want[i])
				}
			}
		})
	}
}

func TestMaskAndDimensions(t *testing.T) {
	c := demoContract(t)
	vars := map[string]any{"kms_key": "vault:k", "storage_class": "archive", "retention_days": json.Number("30")}
	if m := c.Mask(vars); m["kms_key"] != SecretMask || vars["kms_key"] != "vault:k" {
		t.Errorf("Mask = %v, original %v", m, vars)
	}
	if d := c.Dimensions(vars); len(d) != 1 || d["storage_class"] != "archive" {
		t.Errorf("Dimensions = %v", d)
	}
}
