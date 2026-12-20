package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Decision `commit-in-request`: a write answers with its graph version committed. Only
// trellis-api runs here: no compiler, no reconciler.
func TestCommitInRequest(t *testing.T) {
	e := start(t)
	wantGen := func(r response, gen string) {
		t.Helper()
		for _, k := range []string{"revision"} {
			if got := fmt.Sprint(r.body[k]); got != gen {
				t.Fatalf("%s = %s, want %s: %s", k, got, gen, r.raw)
			}
		}
	}
	nodes := func() string {
		return e.sql(`select count(*) || ' versions, ' || count(*) filter (where upper_inf(version)) || ' open' from trellis.node`)
	}

	// Create: the node is in the graph when the 202 comes back.
	r := e.post(ledger).want(t, http.StatusAccepted)
	id, path := r.str("id"), "/v1/intents/"+r.str("id")
	wantGen(r, "1")
	if got := nodes(); got != "1 versions, 1 open" {
		t.Fatalf("after create: %s", got)
	}

	// An exact repeat compiles nothing and still answers 200.
	e.post(ledger).want(t, http.StatusOK)

	// Replace: a new node version, already committed.
	r = e.doWith(http.MethodPut, path, `"1"`, strings.Replace(ledger, `"retention_days":30`, `"retention_days":45`, 1)).
		want(t, http.StatusAccepted)
	wantGen(r, "2")
	if got := nodes(); got != "2 versions, 1 open" {
		t.Fatalf("after replace: %s", got)
	}

	// Delete: the node is closed in the graph; the reconciler would remove it.
	r = e.doWith(http.MethodDelete, path, `"2"`, "").want(t, http.StatusAccepted)
	wantGen(r, "3")
	if r.str("status") != "deleting" {
		t.Fatalf("after delete: status %s", r.str("status"))
	}
	if got := nodes(); got != "2 versions, 0 open" {
		t.Fatalf("after delete: %s", got)
	}
	if got := e.sql(`select count(*) from trellis.intents where id = '` + id + `' and deleted_at is null`); got != "1" {
		t.Fatalf("the intent stays until the reconciler has removed its resources: %s", got)
	}
}

// Decision `commit-in-request`: a compile error is in the 202 itself, held on the intent.
func TestCommitInRequestShowsCompileErrors(t *testing.T) {
	e, _ := startBuckets(t)

	// The "risk" domain has no rule in the mapping file.
	r := e.post(placedBody("payments", "x", "risk", "core-logs", "")).want(t, http.StatusAccepted)
	if r.str("status") != "blocked" || strings.Join(intentErrors(r), ",") != "action_required/PLACEMENT_NOT_MAPPED" {
		t.Fatalf("the 202 must show the held compile: %s", r.raw)
	}
	if got := e.sql(`select compiled_generation from trellis.intents where id = '` + r.str("id") + `'`); got != "0" {
		t.Fatalf("compiled_generation = %s, want 0", got)
	}
	if got := e.sql(`select count(*) from trellis.node`); got != "0" {
		t.Fatalf("nothing may be committed: %s nodes", got)
	}
}

// Decision `commit-in-request`: a write the graph refuses is rolled back with its commit, so
// a 409 leaves nothing behind. Only trellis-api runs.
func TestCommitInRequestRefusalStoresNothing(t *testing.T) {
	e, _ := startBuckets(t)
	snapshot := func() string {
		return e.sql(`select (select count(*) from trellis.intents) || ' intents, ' ||
		                     (select count(*) from trellis.node) || ' node versions, ' ||
		                     (select count(*) from trellis.node_membership) || ' members, ' ||
		                     (select coalesce(max(current_version), 0) from trellis.graph) || ' graph version'`)
	}

	a := e.post(sharedBody("payments", "a", "core-logs", 90)).want(t, http.StatusAccepted).str("id")
	e.post(sharedBody("billing", "b", "core-logs", 90)).want(t, http.StatusAccepted)
	// The owner changes the log bucket, so b can't take it over as it is now.
	e.doWith(http.MethodPut, "/v1/intents/"+a, `"1"`, sharedBody("payments", "a", "core-logs", 60)).want(t, http.StatusAccepted)
	before := snapshot()
	// Each has its own bucket; they share the log bucket, in its second
	// version, and its policy.
	if before != "2 intents, 5 node versions, 6 members, 3 graph version" {
		t.Fatalf("two intents sharing one log bucket: %s", before)
	}

	// Same log bucket, other retention: refused, and nothing stored.
	e.post(sharedBody("search", "c", "core-logs", 30)).wantError(t, http.StatusConflict, "SHARED_RESOURCE_CONFLICT", "vars.log_retention_days")
	// The owner can't delete or re-key the log bucket: refused, nothing changed.
	e.doWith(http.MethodDelete, "/v1/intents/"+a, `"2"`, "").wantError(t, http.StatusConflict, "RESOURCE_IN_USE")
	e.doWith(http.MethodPut, "/v1/intents/"+a, `"2"`, sharedBody("payments", "a", "moved-logs", 60)).
		wantError(t, http.StatusConflict, "RESOURCE_IN_USE")
	if got := snapshot(); got != before {
		t.Fatalf("a refused write changed the database: %s, was %s", got, before)
	}
	if got := e.sql(`select generation || '/' || (delete_requested_at is null) || '/' || status from trellis.intents where id = '` + a + `'`); got != "2/true/pending" {
		t.Fatalf("the owner after the refusals: %s", got)
	}
}
