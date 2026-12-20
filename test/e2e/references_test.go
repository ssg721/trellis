package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// Resources are created in order, and the first one's
// output reaches the ones that use it. In s3-buckets, the shared log bucket
// comes first: its policy and the service's bucket both use it.
func TestCreatedInOrder(t *testing.T) {
	e, _ := startBuckets(t)
	e.run("trellis-compiler")
	// This reconciler creates the log bucket, then stalls before recording
	// it: the log bucket is never ready, so the others must wait.
	stuck := e.run("trellis-reconciler", "TRELLIS_FAKE_STALL_AFTER_CREATE=1h")

	id := e.post(ledgerBuckets).want(t, http.StatusAccepted).str("id")
	eventually(t, "the log bucket to exist", 10*time.Second, func() bool {
		return e.sql(`select count(*) from fake_cloud.resources where `+logBucketRow("payments-logs")) == "1"
	})
	// Two live edges, both to the log bucket: from its policy and from the service's bucket.
	if got := e.sql(`select string_agg(m.resource_name, ',' order by m.resource_name) from trellis.edge e
	                 join trellis.node_membership m on m.node_id = e.from_node_id
	                 join trellis.node_membership t2 on t2.node_id = e.to_node_id and t2.resource_name = 'logs'
	                 where upper_inf(e.version)`); got != "bucket_invoices,logs_policy" {
		t.Fatalf("want live edges bucket_invoices -> logs and logs_policy -> logs, got %s", got)
	}
	time.Sleep(600 * time.Millisecond) // a dozen reconciler ticks
	if got := e.fakeTypes(); got != "AWS::S3::Bucket" {
		t.Fatalf("only the log bucket may exist before it is ready: %s", got)
	}
	if got := e.sql(`select string_agg(m.resource_name || '=' || s.phase || '|' || s.attempts, ',' order by m.resource_name)
	                 from trellis.node_status s join trellis.node_membership m using (graph_id, node_id)
	                 where m.resource_name <> 'logs'`); got != "bucket_invoices=pending|0,logs_policy=pending|0" {
		t.Fatalf("the others must wait untouched: %s", got)
	}
	stuck.kill()

	e.run("trellis-reconciler")
	r := e.waitReady(id)
	outs, _ := r.body["outputs"].(map[string]any)
	arn, _ := outs["log_bucket_arn"].(string)
	arns, _ := outs["bucket_arns"].(map[string]any)
	if !strings.HasPrefix(arn, "arn:fake:AWS::S3::Bucket:") || !strings.HasPrefix(fmt0(arns["invoices"]), "arn:fake:AWS::S3::Bucket:") {
		t.Fatalf("outputs %v", outs)
	}
	// The policy got the log bucket's name and ARN: one whole, one inside a string.
	got := e.sql(`select properties ->> 'Bucket', properties #>> '{PolicyDocument,Statement,0,Resource}'
	              from fake_cloud.resources where type = 'AWS::S3::BucketPolicy'`)
	if got != "payments-logs|"+arn+"/*" {
		t.Errorf("policy properties: %s", got)
	}
	got = e.sql(`select properties ->> 'BucketName', properties #>> '{LoggingConfiguration,DestinationBucketName}'
	             from fake_cloud.resources where type = 'AWS::S3::Bucket' and not (` + logBucketRow("payments-logs") + `)`)
	if got != "ledger-invoices-local-1|payments-logs" {
		t.Errorf("the service's bucket: %s", got)
	}
	if got := e.sql(`select count(*) from fake_cloud.resources`); got != "3" {
		t.Errorf("resources: %s, want 3", got)
	}

	// Compiling again with nodes and edges in place writes nothing.
	snapshot := func() string {
		return e.sql(`select (select current_version from trellis.graph), (select count(*) from trellis.node),
		                     (select count(*) || ':' || count(*) filter (where upper_inf(version)) from trellis.edge)`)
	}
	before := snapshot()
	e.sql(`update trellis.intents set realized_generation = 0, compiled_generation = 0`)
	eventually(t, "a recompile", 10*time.Second, func() bool {
		return e.sql(`select compiled_generation || '/' || realized_generation || '/' || status from trellis.intents`) == "1/1/ready"
	})
	if after := snapshot(); after != before {
		t.Errorf("recompiling wrote to the graph: %s -> %s", before, after)
	}
}

func fmt0(v any) string { s, _ := v.(string); return s }

// Changing that output in fake_cloud re-dispatches the resource
// that uses it, with no spec change.
func TestOutputChangeRedispatches(t *testing.T) {
	e, _ := startBuckets(t)
	e.run("trellis-compiler")
	e.run("trellis-reconciler", "TRELLIS_REFRESH_INTERVAL=200ms")
	id := e.post(ledgerBuckets).want(t, http.StatusAccepted).str("id")
	e.waitReady(id)

	spec := func() string {
		return e.sql(`select (select generation || '/' || compiled_generation from trellis.intents),
		                     (select current_version from trellis.graph), (select count(*) from trellis.node)`)
	}
	before := spec()

	// Someone changes the log bucket outside Trellis: its ARN moves.
	e.sql(`update fake_cloud.resources set outputs = jsonb_set(outputs, '{Arn}', '"arn:fake:moved"') where ` + logBucketRow("payments-logs"))

	eventually(t, "the policy to be applied again with the new ARN", 10*time.Second, func() bool {
		return e.sql(`select properties #>> '{PolicyDocument,Statement,0,Resource}' from fake_cloud.resources where type = 'AWS::S3::BucketPolicy'`) == "arn:fake:moved/*"
	})
	var r response
	eventually(t, "the intent's outputs to follow", 10*time.Second, func() bool {
		r = e.do(http.MethodGet, "/v1/intents/"+id, "")
		outs, _ := r.body["outputs"].(map[string]any)
		return r.str("status") == "ready" && outs["log_bucket_arn"] == "arn:fake:moved"
	})
	if after := spec(); after != before {
		t.Errorf("no spec change, so nothing may be compiled: %s -> %s", before, after)
	}
	if got := e.sql(`select inputs::text like '%arn:fake:moved%' from trellis.node_status s join trellis.node n using (graph_id, node_id)
	                 where n.type = 'AWS::S3::BucketPolicy'`); got != "t" {
		t.Errorf("the policy's recorded inputs must hold the new ARN")
	}
}
