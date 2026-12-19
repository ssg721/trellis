package e2e

import (
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// sql runs one query with psql and returns its output, trimmed.
func (e *env) sql(query string) string {
	e.t.Helper()
	out, err := exec.Command("psql", e.dbURL, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-tAc", query).CombinedOutput()
	if err != nil {
		e.t.Fatalf("psql %q: %v\n%s", query, err, out)
	}
	return strings.TrimSpace(string(out))
}

// sqlErr runs SQL that is expected to fail and returns psql's output.
func (e *env) sqlErr(query string) string {
	e.t.Helper()
	out, err := exec.Command("psql", e.dbURL, "-X", "-v", "ON_ERROR_STOP=1", "-tAc", query).CombinedOutput()
	if err == nil {
		e.t.Fatalf("psql %q succeeded; want an error\n%s", query, out)
	}
	return string(out)
}

// eventually polls cond until it holds or the time is up.
func eventually(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", within, what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (e *env) waitReady(id string) response {
	e.t.Helper()
	var r response
	eventually(e.t, "intent "+id+" to be ready", 15*time.Second, func() bool {
		r = e.do(http.MethodGet, "/v1/intents/"+id, "")
		return r.body["ready"] == true
	})
	return r
}

// An intent reaches ready, with outputs.
func TestIntentReachesReady(t *testing.T) {
	e := start(t)
	e.run("trellis-compiler")
	e.run("trellis-reconciler")

	id := e.post(ledger).want(t, http.StatusAccepted).str("id")
	r := e.waitReady(id)

	outs, _ := r.body["outputs"].(map[string]any)
	if arn, _ := outs["bucket_arn"].(string); !strings.HasPrefix(arn, "arn:fake:AWS::S3::Bucket:fake-") {
		t.Errorf("outputs %v", r.body["outputs"])
	}
	for _, k := range []string{"generation", "compiled_generation", "realized_generation"} {
		if got := r.body[k]; got == nil || got.(interface{ String() string }).String() != "1" {
			t.Errorf("%s = %v, want 1", k, got)
		}
	}
	if r.str("status") != "ready" {
		t.Errorf("status %s", r.str("status"))
	}
	// One node, owned by the intent, written by generation 1; one resource in the cloud.
	got := e.sql(`select count(*), min(n.generation), bool_and(n.intent_id = '` + id + `'), bool_and(m.role = 'owner')
	              from trellis.node n join trellis.node_membership m using (graph_id, node_id)`)
	if got != "1|1|t|t" {
		t.Errorf("node, membership: %s", got)
	}
	if got := e.sql(`select count(*), bool_and(c.external_id = s.external_id), bool_and(s.observed_version = s.desired_version)
	                 from fake_cloud.resources c join trellis.node_status s using (node_id)`); got != "1|t|t" {
		t.Errorf("fake_cloud vs node_status: %s", got)
	}
	// The properties the provider got are the rendered vars.
	if got := e.sql(`select properties #>> '{LifecycleConfiguration,Rules,0,ExpirationInDays}', properties #>> '{VersioningConfiguration,Status}'
	                 from fake_cloud.resources`); got != "30|Enabled" {
		t.Errorf("fake_cloud properties: %s", got)
	}
}

// Kill the reconciler mid-call and restart it: still one resource.
func TestKillReconcilerMidCall(t *testing.T) {
	e := start(t)
	e.run("trellis-compiler")
	// This reconciler creates the resource, then stalls before recording it.
	stuck := e.run("trellis-reconciler", "TRELLIS_FAKE_STALL_AFTER_CREATE=1h")

	id := e.post(ledger).want(t, http.StatusAccepted).str("id")
	eventually(t, "the fake resource to exist", 10*time.Second, func() bool {
		return e.sql(`select count(*) from fake_cloud.resources`) == "1"
	})
	if got := e.sql(`select phase, observed_version is null from trellis.node_status`); got != "pending|t" {
		t.Fatalf("before the kill the result must not be recorded yet: %s", got)
	}
	stuck.kill() // SIGKILL: no cleanup, like a crash

	e.run("trellis-reconciler")
	r := e.waitReady(id)
	if got := e.sql(`select count(*) from fake_cloud.resources`); got != "1" {
		t.Fatalf("resources in fake_cloud after restart: %s, want 1", got)
	}
	if got := e.sql(`select bool_and(c.external_id = s.external_id) from fake_cloud.resources c join trellis.node_status s using (node_id)`); got != "t" {
		t.Errorf("the restarted reconciler must adopt the resource the first one created: %s", got)
	}
	// The retried create carried the same idempotency token.
	if got := e.sql(`select create_token = last_token and create_token ~ '^[0-9a-f]{32}$' from fake_cloud.resources`); got != "t" {
		t.Errorf("the retried create must carry the first call's token: %s",
			e.sql(`select create_token || ' ' || last_token from fake_cloud.resources`))
	}
	if outs, _ := r.body["outputs"].(map[string]any); outs["bucket_arn"] == nil {
		t.Errorf("outputs %v", r.body["outputs"])
	}
}

// Compiling an unchanged intent again writes nothing.
func TestRecompileWritesNothing(t *testing.T) {
	e := start(t)
	e.run("trellis-compiler")
	e.run("trellis-reconciler")
	id := e.post(ledger).want(t, http.StatusAccepted).str("id")
	e.waitReady(id)

	snapshot := func() string {
		return e.sql(`select (select current_version from trellis.graph),
		                     (select count(*) || ':' || max(id) from trellis.node),
		                     (select count(*) from trellis.edge),
		                     (select string_agg(node_id || '@' || desired_version || '/' || observed_version, ',') from trellis.node_status),
		                     (select count(*) from fake_cloud.resources)`)
	}
	before := snapshot()

	// Make the compiler see the intent as not yet compiled, as after a lost
	// commit or a restart, and wait for it to compile and roll up again.
	e.sql(`update trellis.intents set realized_generation = 0, compiled_generation = 0 where id = '` + id + `'`)
	eventually(t, "the intent to be compiled and realised again", 15*time.Second, func() bool {
		return e.sql(`select compiled_generation || '/' || realized_generation || '/' || status from trellis.intents`) == "1/1/ready"
	})
	if after := snapshot(); after != before {
		t.Fatalf("recompiling wrote to the graph:\nbefore %s\nafter  %s", before, after)
	}
	t.Logf("graph unchanged: %s", before)
}

// An overlapping node version is refused by EXCLUDE.
func TestExcludeRefusesOverlap(t *testing.T) {
	e := start(t)
	e.run("trellis-compiler")
	e.run("trellis-reconciler")
	e.waitReady(e.post(ledger).want(t, http.StatusAccepted).str("id"))

	insert := func(versionRange string) (string, error) {
		q := `insert into trellis.node (graph_id, node_id, provider, type, target, identity, properties, intent_id, generation, version)
		      select graph_id, node_id, provider, type, target, identity, properties, intent_id, generation, '` + versionRange + `'
		      from trellis.node limit 1`
		out, err := exec.Command("psql", e.dbURL, "-X", "-v", "ON_ERROR_STOP=1", "-tAc", q).CombinedOutput()
		return string(out), err
	}
	for _, overlap := range []string{"[1,)", "[5,)", "[1,2)"} {
		out, err := insert(overlap)
		if err == nil || !strings.Contains(out, "node_one_truth_per_version") {
			t.Errorf("version %s overlaps the live row and must be refused: %v %s", overlap, err, out)
		}
	}
	// Closing the live row first makes room: the constraint is exact, not blanket.
	out, err := exec.Command("psql", e.dbURL, "-X", "-v", "ON_ERROR_STOP=1", "-c", `begin;
		update trellis.node set version = int4range(1, 2);
		insert into trellis.node (graph_id, node_id, provider, type, target, identity, properties, intent_id, generation, version)
		select graph_id, node_id, provider, type, target, identity, properties, intent_id, generation, '[2,)' from trellis.node;
		rollback;`).CombinedOutput()
	if err != nil {
		t.Errorf("a version after the closed one must be allowed: %v\n%s", err, out)
	}
}
