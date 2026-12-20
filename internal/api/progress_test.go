package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ssg721/trellis/internal/core"
	"github.com/ssg721/trellis/internal/store"
)

func TestIntentProgress(t *testing.T) {
	for _, tt := range []struct {
		name, stored, want             string
		generation, compiled, realized int64
		errs                           []IntentError
	}{
		{"preparing", "pending", "pending", 1, 0, 0, nil},
		{"creating", "pending", "provisioning", 1, 1, 0, nil},
		{"preparing update", "pending", "pending", 2, 1, 1, nil},
		{"updating", "pending", "updating", 2, 2, 1, nil},
		{"ready", "ready", "ready", 2, 2, 2, nil},
		{"stale ready", "ready", "updating", 2, 2, 1, nil},
		{"blocked", "blocked", "blocked", 1, 1, 0, []IntentError{{Message: "No matching subnet. Always retry after fixing the subnet."}}},
		{"failed", "failed", "failed", 1, 0, 0, []IntentError{{Message: "Invalid settings."}}},
		{"deleting", "deleting", "deleting", 3, 3, 2, nil},
		{"transient", "pending", "provisioning", 1, 1, 0, []IntentError{{Message: "Temporary error."}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			row := store.TrellisIntent{Status: tt.stored, Generation: tt.generation, CompiledGeneration: tt.compiled, RealizedGeneration: tt.realized}
			status, message := intentProgress(row, tt.errs)
			if string(status) != tt.want || message == "" {
				t.Fatalf("got %s %q, want %s and a message", status, message, tt.want)
			}
			if (tt.want == "blocked" || tt.want == "failed") && message != tt.errs[0].Message {
				t.Fatalf("problem not explained: %s", message)
			}
			if tt.name == "transient" && !strings.Contains(message, "retry automatically") {
				t.Fatalf("retry not explained: %s", message)
			}
		})
	}
}

func TestIntentResponseFields(t *testing.T) {
	row := store.TrellisIntent{Status: "pending", Generation: 2, CompiledGeneration: 2, RealizedGeneration: 1, Vars: []byte(`{}`)}
	response, err := toIntent(row, &core.Contract{})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"generation", "compiled_generation", "realized_generation", "dimensions", "ready"} {
		if _, exists := fields[key]; exists {
			t.Errorf("internal field %s exposed", key)
		}
	}
	for _, key := range []string{"revision", "status", "message", "vars", "outputs", "errors", "created_at", "updated_at"} {
		if _, exists := fields[key]; !exists {
			t.Errorf("missing field %s", key)
		}
	}
	if string(fields["revision"]) != "2" || string(fields["status"]) != `"updating"` {
		t.Fatalf("unexpected response: %s", body)
	}
	if etag(row.Generation) != `"2"` {
		t.Fatal("ETag changed")
	}
}
