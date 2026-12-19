package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// sharedBody is one service's buckets writing to the log bucket logBucket,
// kept for logDays.
func sharedBody(team, name, logBucket string, logDays int) string {
	return buckets{team: team, name: name, logBucket: logBucket, logDays: logDays}.body()
}

// startShared starts all three programs with s3-buckets loaded.
func startShared(t *testing.T) *env {
	t.Helper()
	e, _ := startBuckets(t)
	e.run("trellis-compiler")
	e.run("trellis-reconciler")
	return e
}

// sharedTypes is fakeTypes for two services sharing one log bucket: two
// service buckets, the log bucket and its policy.
const sharedTypes = "AWS::S3::Bucket,AWS::S3::Bucket,AWS::S3::Bucket,AWS::S3::BucketPolicy"

// Two intents share one resource; a third with different
// config gets 409.
func TestTwoIntentsShareOne(t *testing.T) {
	e := startShared(t)
	a := e.post(sharedBody("payments", "a", "core-logs", 90)).want(t, http.StatusAccepted).str("id")
	ra := e.waitReady(a)
	b := e.post(sharedBody("billing", "b", "core-logs", 90)).want(t, http.StatusAccepted).str("id")
	rb := e.waitReady(b)

	if got := e.fakeTypes(); got != sharedTypes {
		t.Fatalf("fake_cloud: %s, want one log bucket and policy, and two service buckets", got)
	}
	oa, _ := ra.body["outputs"].(map[string]any)
	ob, _ := rb.body["outputs"].(map[string]any)
	if oa["log_bucket_arn"] == nil || oa["log_bucket_arn"] != ob["log_bucket_arn"] {
		t.Errorf("both intents must see the same log bucket: %v vs %v", oa["log_bucket_arn"], ob["log_bucket_arn"])
	}

	// The operator views show the sharing.
	res := e.do(http.MethodGet, "/v1/resources?type=AWS::S3::Bucket", "").want(t, http.StatusOK)
	items, _ := res.body["items"].([]any)
	var n map[string]any
	for _, it := range items {
		m, _ := it.(map[string]any)
		if c, _ := m["consumers"].([]any); len(c) > 0 {
			n = m
		}
	}
	if len(items) != 3 || n == nil {
		t.Fatalf("resources: %s", res.raw)
	}
	consumers, _ := n["consumers"].([]any)
	if n["owner"] != a || len(consumers) != 1 || consumers[0] != b || n["phase"] != "ready" {
		t.Errorf("log bucket: owner %v consumers %v phase %v", n["owner"], consumers, n["phase"])
	}
	g := e.do(http.MethodGet, "/v1/graph?graph_type=aws", "").want(t, http.StatusOK)
	nodes, _ := g.body["nodes"].([]any)
	edges, _ := g.body["edges"].([]any)
	if len(nodes) != 4 || len(edges) != 3 {
		t.Errorf("graph: %d nodes, %d edges; want 4 and 3: %s", len(nodes), len(edges), g.raw)
	}
	for _, e2 := range edges {
		if m, _ := e2.(map[string]any); m["to"] != n["id"] {
			t.Errorf("every edge must point at the shared log bucket: %v", m)
		}
	}
	e.do(http.MethodGet, "/v1/resources/"+fmt.Sprint(n["id"]), "").want(t, http.StatusOK)
	e.do(http.MethodGet, "/v1/resources?team=billing&type=AWS::S3::Bucket", "").want(t, http.StatusOK)
	e.do(http.MethodGet, "/v1/graph?graph_type=nope", "").wantError(t, http.StatusNotFound, "NOT_FOUND")

	// A third intent wants the same log bucket kept for another time: refused, naming the var.
	e.post(sharedBody("search", "c", "core-logs", 30)).wantError(t, http.StatusConflict, "SHARED_RESOURCE_CONFLICT", "vars.log_retention_days")
	// So is a consumer changing it.
	e.doWith(http.MethodPut, "/v1/intents/"+b, `"1"`, sharedBody("billing", "b", "core-logs", 30)).
		wantError(t, http.StatusConflict, "SHARED_RESOURCE_CONFLICT", "vars.log_retention_days")
	// Another log bucket name is another resource.
	e.waitReady(e.post(sharedBody("search", "c", "edge-logs", 30)).want(t, http.StatusAccepted).str("id"))
	if got := e.sql(`select count(*) from fake_cloud.resources where type = 'AWS::S3::BucketPolicy'`); got != "2" {
		t.Errorf("log buckets: %s, want 2", got)
	}
}

// The owner can't delete it while a consumer exists. After the
// consumer leaves, it can.
func TestOwnerWaitsForConsumers(t *testing.T) {
	e := startShared(t)
	a := e.post(sharedBody("payments", "a", "core-logs", 90)).want(t, http.StatusAccepted).str("id")
	e.waitReady(a)
	b := e.post(sharedBody("billing", "b", "core-logs", 90)).want(t, http.StatusAccepted).str("id")
	e.waitReady(b)

	e.doWith(http.MethodDelete, "/v1/intents/"+a, `"1"`, "").wantError(t, http.StatusConflict, "RESOURCE_IN_USE")
	// Nor can it re-key the shared log bucket.
	e.doWith(http.MethodPut, "/v1/intents/"+a, `"1"`, sharedBody("payments", "a", "moved-logs", 90)).
		wantError(t, http.StatusConflict, "RESOURCE_IN_USE")

	// The consumer leaves: its bucket goes, the log bucket stays.
	e.doWith(http.MethodDelete, "/v1/intents/"+b, `"1"`, "").want(t, http.StatusAccepted)
	eventually(t, "b to be gone", 10*time.Second, func() bool {
		return e.do(http.MethodGet, "/v1/intents/"+b, "").status == http.StatusNotFound
	})
	if got := e.fakeTypes(); got != "AWS::S3::Bucket,AWS::S3::Bucket,AWS::S3::BucketPolicy" {
		t.Fatalf("after the consumer left: %s", got)
	}
	if got := e.do(http.MethodGet, "/v1/intents/"+a, "").str("status"); got != "ready" {
		t.Errorf("the owner is unaffected: %s", got)
	}

	// Now the owner can.
	e.doWith(http.MethodDelete, "/v1/intents/"+a, `"1"`, "").want(t, http.StatusAccepted)
	eventually(t, "a to be gone", 10*time.Second, func() bool {
		return e.do(http.MethodGet, "/v1/intents/"+a, "").status == http.StatusNotFound
	})
	if got := e.fakeTypes(); got != "" {
		t.Errorf("fake_cloud: %s, want empty", got)
	}
}

// The checks hold when two requests race past the API: the compiler and
// the database refuse what the API's preview would have.
func TestBackstops(t *testing.T) {
	e := startShared(t)
	a := e.post(sharedBody("payments", "a", "core-logs", 90)).want(t, http.StatusAccepted).str("id")
	e.waitReady(a)

	// A conflicting intent that got past the API (inserted directly): the
	// compiler holds it as failed, with the error on the intent.
	c := e.sql(`insert into trellis.intents (request) values ('{"definition":"s3-buckets","version":1,"team":"search","name":"c",
	            "vars":{"environment":"env-fake-1","domain":"payments","service":"c","placement_overrides":{},
	            "buckets":{"invoices":{"retention_days":30}},"log_bucket":"core-logs","log_retention_days":30}}') returning id`)
	r := e.waitStatus(c, "failed")
	if errs := strings.Join(intentErrors(r), ","); errs != "invalid/SHARED_RESOURCE_CONFLICT" {
		t.Errorf("errors: %s", errs)
	}
	if msg := r.raw; !strings.Contains(msg, "vars.log_retention_days") {
		t.Errorf("the message must name the var: %s", msg)
	}
	time.Sleep(500 * time.Millisecond)
	if got := e.sql(`select compiled_generation || '/' || status from trellis.intents where id = '` + c + `'`); got != "0/failed" {
		t.Errorf("an invalid compile isn't retried: %s", got)
	}

	b := e.post(sharedBody("billing", "b", "core-logs", 90)).want(t, http.StatusAccepted).str("id")
	e.waitReady(b)

	// The database refuses to close a node another intent uses (TR002),
	// whoever asks.
	out := e.sqlErr(`update trellis.intents set generation = generation + 1 where id = '` + a + `';
		select trellis.apply_change(jsonb_build_object('graph_id', (select id from trellis.graph), 'intent_id', '` + a + `',
		  'generation', (select generation from trellis.intents where id = '` + a + `'),
		  'close', (select jsonb_agg(node_id) from trellis.node where type = 'AWS::S3::BucketPolicy'), 'membership', '[]'::jsonb))`)
	if !strings.Contains(out, "still used by another intent") {
		t.Errorf("apply_change closing a shared node in use: %s", out)
	}

	// An owner's delete that got past the API: held as blocked until the
	// consumer leaves, then finished by POST /retries.
	e.sql(`update trellis.intents set delete_requested_at = now(), generation = generation + 1, status = 'deleting' where id = '` + a + `'`)
	eventually(t, "the in-use error on the owner", 10*time.Second, func() bool {
		return strings.Join(intentErrors(e.do(http.MethodGet, "/v1/intents/"+a, "")), ",") == "action_required/RESOURCE_IN_USE"
	})
	if got := e.fakeTypes(); got != sharedTypes {
		t.Fatalf("nothing may be deleted yet: %s", got)
	}
	e.doWith(http.MethodDelete, "/v1/intents/"+b, `"1"`, "").want(t, http.StatusAccepted)
	eventually(t, "b to be gone", 10*time.Second, func() bool {
		return e.do(http.MethodGet, "/v1/intents/"+b, "").status == http.StatusNotFound
	})
	e.retry(a)
	eventually(t, "a to be gone", 10*time.Second, func() bool {
		return e.do(http.MethodGet, "/v1/intents/"+a, "").status == http.StatusNotFound
	})
	if got := e.fakeTypes(); got != "" {
		t.Errorf("fake_cloud: %s, want empty", got)
	}
}
