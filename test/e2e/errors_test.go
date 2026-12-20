package e2e

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fault makes the fake provider fail calls for a resource type.
// remaining < 0 means every call, until the fault is cleared.
func (e *env) fault(typ, class, code string, remaining int) {
	e.t.Helper()
	rem := "null"
	if remaining >= 0 {
		rem = fmt.Sprint(remaining)
	}
	e.sql(fmt.Sprintf(`insert into fake_cloud.faults (type, class, code, message, remaining)
	                   values ('%s', '%s', '%s', 'injected: %s', %s)`, typ, class, code, code, rem))
}

func (e *env) clearFaults() { e.t.Helper(); e.sql(`delete from fake_cloud.faults`) }

// waitStatus polls the intent until its status is want.
func (e *env) waitStatus(id, want string) response {
	e.t.Helper()
	var r response
	eventually(e.t, "intent status "+want, 15*time.Second, func() bool {
		r = e.do(http.MethodGet, "/v1/intents/"+id, "")
		return r.str("status") == want
	})
	return r
}

// intentErrors returns the intent's errors as "class/code" strings.
func intentErrors(r response) []string {
	var out []string
	list, _ := r.body["errors"].([]any)
	for _, x := range list {
		m, _ := x.(map[string]any)
		out = append(out, fmt.Sprintf("%v/%v", m["class"], m["code"]))
		if len(m) != 3 {
			out = append(out, fmt.Sprintf("unexpected fields: %v", m))
		}
	}
	return out
}

func (e *env) bucketStatus() string {
	return e.sql(`select s.phase || '|' || s.attempts from trellis.node_status s join trellis.node n using (graph_id, node_id)
	              where n.type = 'AWS::S3::Bucket'`)
}

func (e *env) retry(id string) response {
	return e.do(http.MethodPost, "/v1/intents/"+id+"/retries", "").want(e.t, http.StatusAccepted)
}

// Each class lands in the right phase, and the intent shows the error.
func TestErrorClasses(t *testing.T) {
	t.Run("transient: retried with backoff until it works", func(t *testing.T) {
		e := start(t)
		e.run("trellis-compiler")
		e.run("trellis-reconciler")
		e.fault("AWS::S3::Bucket", "transient", "THROTTLED", 2)
		id := e.post(ledger).want(t, http.StatusAccepted).str("id")

		r := e.waitStatus(id, "provisioning")
		eventually(t, "the throttling error on the intent", 10*time.Second, func() bool {
			r = e.do(http.MethodGet, "/v1/intents/"+id, "")
			return strings.Join(intentErrors(r), ",") == "transient/THROTTLED"
		})
		started := time.Now()
		r = e.waitReady(id)
		if errs := intentErrors(r); len(errs) != 0 {
			t.Errorf("a ready intent shows no errors: %v", errs)
		}
		if got := e.bucketStatus(); got != "ready|0" {
			t.Errorf("bucket: %s", got)
		}
		if got := e.sql(`select count(*) from fake_cloud.resources`); got != "1" {
			t.Errorf("resources: %s", got)
		}
		t.Logf("ready %.1fs after the error showed (backoff 1s, then 2s)", time.Since(started).Seconds())
	})

	t.Run("invalid: failed, never retried", func(t *testing.T) {
		e := start(t)
		e.run("trellis-compiler")
		e.run("trellis-reconciler")
		e.fault("AWS::S3::Bucket", "invalid", "BAD_CONFIG", -1)
		id := e.post(ledger).want(t, http.StatusAccepted).str("id")

		r := e.waitStatus(id, "failed")
		if errs := strings.Join(intentErrors(r), ","); errs != "invalid/BAD_CONFIG" {
			t.Errorf("errors: %s", errs)
		}
		time.Sleep(time.Second) // 20 reconciler ticks
		e.retry(id)             // /retries doesn't touch failed resources
		time.Sleep(500 * time.Millisecond)
		if got := e.bucketStatus(); got != "failed|1" {
			t.Errorf("a failed node is tried once: %s", got)
		}
		if r.str("status") == "ready" {
			t.Errorf("unexpected status: %s", r.str("status"))
		}
	})

	t.Run("action_required: blocked until /retries", func(t *testing.T) {
		e := start(t)
		e.run("trellis-compiler")
		e.run("trellis-reconciler")
		e.fault("AWS::S3::Bucket", "action_required", "QUOTA_EXCEEDED", -1)
		id := e.post(ledger).want(t, http.StatusAccepted).str("id")

		r := e.waitStatus(id, "blocked")
		if errs := strings.Join(intentErrors(r), ","); errs != "action_required/QUOTA_EXCEEDED" {
			t.Errorf("errors: %s", errs)
		}
		if got := e.sql(`select next_attempt_at > now() + interval '29 minutes' from trellis.node_status`); got != "t" {
			t.Errorf("a blocked node waits 30 minutes before its next try")
		}

		// Retrying before the cause is fixed: tried again, still blocked.
		e.retry(id)
		eventually(t, "a second attempt", 5*time.Second, func() bool { return e.bucketStatus() == "blocked|2" })

		// Fix the cause, retry: ready.
		e.clearFaults()
		e.retry(id)
		r = e.waitReady(id)
		if errs := intentErrors(r); len(errs) != 0 {
			t.Errorf("errors after the fix: %v", errs)
		}
	})
}

// Nodes that depend on a stuck node wait. Also, it
// clears after POST /retries.
func TestDependentsWait(t *testing.T) {
	e, _ := startBuckets(t)
	e.run("trellis-compiler")
	e.run("trellis-reconciler")
	e.fault("AWS::S3::Bucket", "action_required", "QUOTA_EXCEEDED", -1)
	id := e.post(ledgerBuckets).want(t, http.StatusAccepted).str("id")

	e.waitStatus(id, "blocked")
	time.Sleep(600 * time.Millisecond)
	if got := e.sql(`select s.phase || '|' || s.attempts from trellis.node_status s join trellis.node n using (graph_id, node_id)
	                 where n.type = 'AWS::S3::BucketPolicy'`); got != "pending|0" {
		t.Fatalf("the log bucket's policy must wait untouched behind the blocked bucket: %s", got)
	}
	if got := e.sql(`select count(*) from fake_cloud.resources`); got != "0" {
		t.Fatalf("nothing may exist yet: %s", got)
	}

	e.clearFaults()
	e.retry(id)
	r := e.waitReady(id)
	outs, _ := r.body["outputs"].(map[string]any)
	if arns, _ := outs["bucket_arns"].(map[string]any); outs["log_bucket_arn"] == nil || arns["invoices"] == nil {
		t.Errorf("outputs: %v", outs)
	}
	if got := e.sql(`select count(*) from fake_cloud.resources`); got != "3" {
		t.Errorf("resources: %s", got)
	}
}

// /retries on an id that doesn't exist, or isn't one.
func TestRetryUnknown(t *testing.T) {
	e := start(t)
	e.do(http.MethodPost, "/v1/intents/3f1e8a52-9a1b-4c7e-9d0a-2b6c4e8f1a7d/retries", "").wantError(t, http.StatusNotFound, "NOT_FOUND")
	e.do(http.MethodPost, "/v1/intents/nope/retries", "").wantError(t, http.StatusBadRequest, "INVALID_REQUEST", "id")
}

// A refresh read that fails leaves the node ready and backs off, instead of
// reading again on every tick.
func TestReadFailureBacksOff(t *testing.T) {
	e := start(t)
	e.run("trellis-compiler")
	e.run("trellis-reconciler", "TRELLIS_REFRESH_INTERVAL=100ms")
	id := e.post(ledger).want(t, http.StatusAccepted).str("id")
	e.waitReady(id)

	e.sql(`insert into fake_cloud.faults (type, operation, class, code, remaining)
	       values ('AWS::S3::Bucket', 'read', 'transient', 'READ_THROTTLED', 1000)`)
	reads := func() int {
		n, _ := strconv.Atoi(e.sql(`select 1000 - remaining from fake_cloud.faults where code = 'READ_THROTTLED'`))
		return n
	}
	eventually(t, "a failed read", 5*time.Second, func() bool { return reads() >= 1 })
	time.Sleep(2500 * time.Millisecond) // 50 ticks at 50ms

	// Backoff 1s, then 2s: at most 3 reads in 2.5s, not one per tick.
	if n := reads(); n > 3 {
		t.Errorf("%d failed reads in 2.5s: reads must back off", n)
	}
	if got := e.bucketStatus(); !strings.HasPrefix(got, "ready|") || got == "ready|0" {
		t.Errorf("bucket after failed reads: %s, want ready with attempts counted", got)
	}
	if r := e.do(http.MethodGet, "/v1/intents/"+id, ""); r.str("status") != "ready" || len(intentErrors(r)) != 0 {
		t.Errorf("a failed read changes nothing users see: %v", r.body)
	}

	// The cloud answers again: the next read succeeds and clears the count.
	e.clearFaults()
	eventually(t, "a successful read", 10*time.Second, func() bool { return e.bucketStatus() == "ready|0" })
}
