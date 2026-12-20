package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// owner returns who owns the log bucket named name, as operators see it.
func (e *env) owner(name string) any {
	e.t.Helper()
	res := e.do(http.MethodGet, "/v1/resources?type=AWS::S3::Bucket", "").want(e.t, http.StatusOK)
	items, _ := res.body["items"].([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		if outputs, _ := m["outputs"].(map[string]any); outputs["BucketName"] == name {
			return m["owner"]
		}
	}
	return nil
}

// waitGone waits until a deleted intent is gone.
func (e *env) waitGone(id string) {
	e.t.Helper()
	eventually(e.t, id+" to be gone", 15*time.Second, func() bool {
		return e.do(http.MethodGet, "/v1/intents/"+id, "").status == http.StatusNotFound
	})
}

// An owner leaves while two others use its log bucket. The first to join
// owns the bucket and its policy from then on, the cloud is left alone, and
// only the last one to leave deletes them.
func TestOwnerHandsOver(t *testing.T) {
	e := startShared(t)
	var ids [3]string
	for i, team := range []string{"payments", "billing", "search"} {
		ids[i] = e.post(sharedBody(team, team, "core-logs", 90)).want(t, http.StatusAccepted).str("id")
		e.waitReady(ids[i])
	}
	a, b, c := ids[0], ids[1], ids[2]
	shared := func() string {
		return e.sql(`select string_agg(r::text, ' ' order by external_id) from fake_cloud.resources r
			where (` + logBucketRow("core-logs") + `) or type = 'AWS::S3::BucketPolicy'`)
	}
	before := shared()

	e.doWith(http.MethodDelete, "/v1/intents/"+a, `"1"`, "").want(t, http.StatusAccepted)
	e.waitGone(a)
	if after := shared(); after != before {
		t.Errorf("a handover must not call the cloud:\n  before %s\n  after  %s", before, after)
	}
	if got := e.owner("core-logs"); got != b {
		t.Fatalf("the owner is %v, want the first to join, %s", got, b)
	}
	for _, id := range []string{b, c} {
		if got := e.do(http.MethodGet, "/v1/intents/"+id, "").str("status"); got != "ready" {
			t.Errorf("%s must not notice: %s", id, got)
		}
	}

	// The new owner changes the bucket. c asked for something else now, so it
	// can't take over until it asks for the same.
	e.doWith(http.MethodPut, "/v1/intents/"+b, `"1"`, sharedBody("billing", "billing", "core-logs", 60)).want(t, http.StatusAccepted)
	e.waitGeneration(b, 2)
	if after := shared(); after == before {
		t.Error("the new owner's change must reach the cloud")
	}
	e.doWith(http.MethodDelete, "/v1/intents/"+b, `"2"`, "").wantError(t, http.StatusConflict, "RESOURCE_IN_USE")
	e.doWith(http.MethodPut, "/v1/intents/"+c, `"1"`, sharedBody("search", "search", "core-logs", 60)).want(t, http.StatusAccepted)
	e.waitGeneration(c, 2)
	e.doWith(http.MethodDelete, "/v1/intents/"+b, `"2"`, "").want(t, http.StatusAccepted)
	e.waitGone(b)
	if got := e.owner("core-logs"); got != c {
		t.Errorf("the owner is %v, want %s", got, c)
	}

	// Alone, c deletes it.
	e.doWith(http.MethodDelete, "/v1/intents/"+c, `"2"`, "").want(t, http.StatusAccepted)
	e.waitGone(c)
	if got := e.fakeTypes(); got != "" {
		t.Errorf("fake_cloud: %s, want empty", got)
	}
}

// The new owner answers for the delete: it isn't gone before the resource is,
// and it shows why. trellis-compiler hands over as the API does.
func TestNewOwnerWaitsForItsDelete(t *testing.T) {
	e := startShared(t)
	a := e.post(sharedBody("payments", "a", "core-logs", 90)).want(t, http.StatusAccepted).str("id")
	b := e.post(sharedBody("billing", "b", "core-logs", 90)).want(t, http.StatusAccepted).str("id")
	e.waitReady(a)
	e.waitReady(b)
	e.sql(`update trellis.intents set delete_requested_at = now(), generation = generation + 1, status = 'deleting' where id = '` + a + `'`)
	e.waitGone(a)
	if got := e.owner("core-logs"); got != b {
		t.Fatalf("the owner is %v, want %s", got, b)
	}

	e.sql(`insert into fake_cloud.faults (type, operation, class, code) values ('AWS::S3::BucketPolicy', 'delete', 'action_required', 'DENIED')`)
	e.doWith(http.MethodDelete, "/v1/intents/"+b, `"1"`, "").want(t, http.StatusAccepted)
	eventually(t, "the refused delete on the new owner", 10*time.Second, func() bool {
		return strings.Join(intentErrors(e.do(http.MethodGet, "/v1/intents/"+b, "")), ",") == "action_required/DENIED"
	})
	e.clearFaults()
	e.retry(b)
	e.waitGone(b)
	if got := e.fakeTypes(); got != "" {
		t.Errorf("fake_cloud: %s, want empty", got)
	}
}

// The owner leaves while the cloud is still making the log bucket. The create
// carries on, and there is one bucket, not two.
func TestHandoverDuringCreate(t *testing.T) {
	e, _ := startBuckets(t)
	e.run("trellis-compiler")
	e.run("trellis-reconciler", "TRELLIS_FAKE_CREATE_TAKES=2s")
	a := e.post(sharedBody("payments", "a", "core-logs", 90)).want(t, http.StatusAccepted).str("id")
	b := e.post(sharedBody("billing", "b", "core-logs", 90)).want(t, http.StatusAccepted).str("id")
	count := func() string {
		return e.sql(`select count(*) from fake_cloud.resources where ` + logBucketRow("core-logs"))
	}
	eventually(t, "the create to start", 10*time.Second, func() bool { return count() == "1" })
	made := e.sql(`select external_id from fake_cloud.resources where ` + logBucketRow("core-logs"))

	e.doWith(http.MethodDelete, "/v1/intents/"+a, `"1"`, "").want(t, http.StatusAccepted)
	eventually(t, "b to be ready", 40*time.Second, func() bool {
		return e.do(http.MethodGet, "/v1/intents/"+b, "").str("status") == "ready"
	})
	e.waitGone(a)
	if got := fmt.Sprint(count(), " ", e.sql(`select external_id from fake_cloud.resources where `+logBucketRow("core-logs"))); got != "1 "+made {
		t.Errorf("log buckets: %s, want the one that was being made, %s", got, made)
	}
	if got := e.owner("core-logs"); got != b {
		t.Errorf("the owner is %v, want %s", got, b)
	}
}
