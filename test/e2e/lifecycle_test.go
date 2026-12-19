package e2e

import (
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (e *env) load(name string) {
	e.t.Helper()
	if code, out := e.template("load", filepath.Join(repoRoot, "test/intents", name+".yaml")); code != 0 {
		e.t.Fatalf("load %s: %s", name, out)
	}
}

// pairBody is the ledger service with two buckets, invoices and archive.
func pairBody(invoices, archive int) buckets {
	return buckets{team: "payments", name: "ledger",
		buckets: fmt.Sprintf(`{"invoices":{"retention_days":%d},"archive":{"retention_days":%d}}`, invoices, archive)}
}

func (e *env) waitGeneration(id string, gen int) response {
	e.t.Helper()
	var r response
	eventually(e.t, fmt.Sprintf("generation %d realised", gen), 15*time.Second, func() bool {
		r = e.do(http.MethodGet, "/v1/intents/"+id, "")
		return fmt.Sprint(r.body["realized_generation"]) == fmt.Sprint(gen) && r.body["ready"] == true
	})
	return r
}

// A PUT changes only the changed node, and the three
// generations line up again. A stale If-Match gets 412.
func TestReplaceChangesOnlyTheChangedNode(t *testing.T) {
	e, _ := startBuckets(t)
	e.run("trellis-compiler")
	e.run("trellis-reconciler")
	id := e.post(pairBody(7, 30).body()).want(t, http.StatusAccepted).str("id")
	e.waitReady(id)

	// The service's buckets: name, node versions, retention, last change.
	perResource := func() string {
		return e.sql(`select string_agg(m.resource_name || ':' || (select count(*) from trellis.node n2 where n2.node_id = m.node_id)
		                     || ':' || (c.properties #>> '{LifecycleConfiguration,Rules,0,ExpirationInDays}') || ':' || extract(epoch from c.updated_at),
		                     ' ' order by m.resource_name)
		              from trellis.node_membership m join fake_cloud.resources c using (node_id) where m.resource_name like 'bucket\_%'`)
	}
	before := perResource()
	invoicesBefore := strings.Fields(before)[1] // "bucket_invoices:..." sorts after "bucket_archive:..."
	shared := func() string {
		return e.sql(`select string_agg(node_id || '@' || desired_version, ',' order by node_id) from trellis.node_status s
		              join trellis.node_membership m using (graph_id, node_id) where m.resource_name in ('logs', 'logs_policy')`)
	}
	sharedBefore := shared()

	path := "/v1/intents/" + id
	e.doWith(http.MethodPut, path, "", pairBody(7, 60).body()).wantError(t, http.StatusPreconditionRequired, "PRECONDITION_REQUIRED")
	e.doWith(http.MethodPut, path, `"7"`, pairBody(7, 60).body()).wantError(t, http.StatusPreconditionFailed, "PRECONDITION_FAILED")

	r := e.doWith(http.MethodPut, path, `"1"`, pairBody(7, 60).body()).want(t, http.StatusAccepted)
	if r.header.Get("ETag") != `"2"` || r.str("status") != "pending" {
		t.Fatalf("PUT: ETag %s status %s", r.header.Get("ETag"), r.str("status"))
	}
	// The old ETag is stale now.
	e.doWith(http.MethodPut, path, `"1"`, pairBody(7, 90).body()).wantError(t, http.StatusPreconditionFailed, "PRECONDITION_FAILED")

	g := e.waitGeneration(id, 2)
	for _, k := range []string{"generation", "compiled_generation", "realized_generation"} {
		if fmt.Sprint(g.body[k]) != "2" {
			t.Errorf("%s = %v, want 2", k, g.body[k])
		}
	}
	after := perResource()
	f := strings.Fields(after)
	if !strings.HasPrefix(f[0], "bucket_archive:2:60:") {
		t.Errorf("archive must have a second version with 60 days: %s", f[0])
	}
	if f[1] != invoicesBefore {
		t.Errorf("invoices must be untouched:\nbefore %s\nafter  %s", invoicesBefore, f[1])
	}
	if got := shared(); got != sharedBefore {
		t.Errorf("the log bucket and its policy must be untouched:\nbefore %s\nafter  %s", sharedBefore, got)
	}
	if got := e.sql(`select current_version from trellis.graph`); got != "2" {
		t.Errorf("graph version %s, want 2", got)
	}

	// The same spec again changes nothing.
	same := e.doWith(http.MethodPut, path, `"2"`, pairBody(7, 60).body()).want(t, http.StatusOK)
	if same.header.Get("ETag") != `"2"` {
		t.Errorf("a no-op PUT must keep the ETag: %s", same.header.Get("ETag"))
	}
	// What can't change.
	moved := pairBody(7, 60)
	moved.domain = "search"
	e.doWith(http.MethodPut, path, `"2"`, moved.body()).wantError(t, http.StatusBadRequest, "IMMUTABLE_FIELD", "vars.domain")
	e.doWith(http.MethodPut, path, `"2"`, strings.Replace(pairBody(7, 60).body(), `"name":"ledger"`, `"name":"other"`, 1)).wantError(t, http.StatusBadRequest, "IMMUTABLE_FIELD", "name")
	e.doWith(http.MethodPut, path, `"2"`, strings.Replace(pairBody(7, 60).body(), `"team":"payments"`, `"team":"billing"`, 1)).wantError(t, http.StatusBadRequest, "IMMUTABLE_FIELD", "team")
	v2 := pairBody(7, 60)
	v2.version = "2"
	e.doWith(http.MethodPut, path, `"2"`, v2.body()).wantError(t, http.StatusBadRequest, "NO_MIGRATION_PATH", "version")
	e.doWith(http.MethodPut, path, `"2"`, pairBody(0, 60).body()).wantError(t, http.StatusBadRequest, "INVALID_REQUEST", "vars.buckets.invoices.retention_days")
	e.doWith(http.MethodPut, path, `"2"`, strings.Replace(pairBody(7, 60).body(), `"vars"`, `"resources":{},"vars"`, 1)).wantError(t, http.StatusBadRequest, "INVALID_REQUEST", "resources")
	e.doWith(http.MethodPut, "/v1/intents/3f1e8a52-9a1b-4c7e-9d0a-2b6c4e8f1a7d", `"1"`, pairBody(7, 60).body()).wantError(t, http.StatusNotFound, "NOT_FOUND")

	// Dropping a bucket removes only that bucket: buckets are keyed by name.
	archiveNode := e.sql(`select node_id from trellis.node_membership where resource_name = 'bucket_archive'`)
	e.doWith(http.MethodPut, path, `"2"`, buckets{team: "payments", name: "ledger", buckets: `{"invoices":{"retention_days":7}}`}.body()).
		want(t, http.StatusAccepted)
	e.waitGeneration(id, 3)
	if got := e.sql(`select string_agg(type, ',' order by type) from fake_cloud.resources`); got != "AWS::S3::Bucket,AWS::S3::Bucket,AWS::S3::BucketPolicy" {
		t.Errorf("after dropping archive: %s", got)
	}
	if got := e.sql(`select count(*) from fake_cloud.resources where node_id = '` + archiveNode + `'`); got != "0" {
		t.Errorf("the archive bucket must be gone")
	}
	if got := strings.Fields(perResource())[0]; got != invoicesBefore {
		t.Errorf("invoices must still be untouched: %s, was %s", got, invoicesBefore)
	}
}

// DELETE leaves nothing in fake_cloud, deleting in reverse
// dependency order.
func TestDeleteTearsDown(t *testing.T) {
	e, _ := startBuckets(t)
	e.run("trellis-compiler")
	e.run("trellis-reconciler")
	id := e.post(ledgerBuckets).want(t, http.StatusAccepted).str("id")
	e.waitReady(id)
	path := "/v1/intents/" + id

	// Deleting the log bucket's policy will fail until the fault is cleared.
	e.sql(`insert into fake_cloud.faults (type, operation, class, code) values ('AWS::S3::BucketPolicy', 'delete', 'action_required', 'POLICY_LOCKED')`)

	e.doWith(http.MethodDelete, path, "", "").wantError(t, http.StatusPreconditionRequired, "PRECONDITION_REQUIRED")
	e.doWith(http.MethodDelete, path, `"5"`, "").wantError(t, http.StatusPreconditionFailed, "PRECONDITION_FAILED")
	r := e.doWith(http.MethodDelete, path, `"1"`, "").want(t, http.StatusAccepted)
	if r.str("status") != "deleting" || r.header.Get("ETag") != `"2"` {
		t.Fatalf("DELETE: %s %s", r.str("status"), r.header.Get("ETag"))
	}
	// A retried DELETE, even with the old ETag, changes nothing.
	e.doWith(http.MethodDelete, path, `"1"`, "").want(t, http.StatusAccepted)
	// A deleting intent can't change.
	e.doWith(http.MethodPut, path, `"2"`, ledgerBuckets).wantError(t, http.StatusConflict, "INTENT_DELETING")

	eventually(t, "the stuck delete on the intent", 10*time.Second, func() bool {
		g := e.do(http.MethodGet, path, "")
		return g.str("status") == "deleting" && strings.Join(intentErrors(g), ",") == "action_required/POLICY_LOCKED"
	})
	time.Sleep(600 * time.Millisecond)
	// The service's bucket is gone; the log bucket waits for the policy that uses it.
	if got := e.sql(`select string_agg(type || coalesce(':' || (properties ->> 'BucketName'), ''), ',' order by type) from fake_cloud.resources`); got != "AWS::S3::Bucket:payments-logs,AWS::S3::BucketPolicy" {
		t.Fatalf("the log bucket must wait for the policy that uses it: %s", got)
	}

	e.clearFaults()
	e.retry(id)
	eventually(t, "the intent to be gone", 10*time.Second, func() bool {
		return e.do(http.MethodGet, path, "").status == http.StatusNotFound
	})
	checks := map[string]string{
		`select count(*) from fake_cloud.resources`:                                             "0",
		`select count(*) from trellis.node_status`:                                              "0",
		`select count(*) from trellis.node_membership`:                                          "0",
		`select count(*) from trellis.node where upper_inf(version)`:                            "0",
		`select count(*) from trellis.edge where upper_inf(version)`:                            "0",
		`select count(*) from trellis.intents where deleted_at is not null`:                     "1",
		`select status || '/' || realized_generation || '/' || generation from trellis.intents`: "deleting/2/2",
	}
	for q, want := range checks {
		if got := e.sql(q); got != want {
			t.Errorf("%s = %s, want %s", q, got, want)
		}
	}
	e.doWith(http.MethodDelete, path, `"2"`, "").wantError(t, http.StatusNotFound, "NOT_FOUND")
	// The name is free again.
	e.post(ledgerBuckets).want(t, http.StatusAccepted)
}

// Filters by dimension return the right intents.
func TestListFilters(t *testing.T) {
	e := start(t)
	e.run("trellis-compiler")
	e.run("trellis-reconciler")
	body := func(team, name, class string) string {
		return fmt.Sprintf(`{"definition":"s3-bucket","team":"%s","name":"%s","vars":{"retention_days":7,"kms_key":"vault:k","data_classification":"%s"}}`, team, name, class)
	}
	ids := map[string]string{}
	for _, x := range [][3]string{{"payments", "a", "internal"}, {"payments", "b", "confidential"}, {"billing", "c", "confidential"}, {"billing", "d", "confidential"}} {
		ids[x[1]] = e.post(body(x[0], x[1], x[2])).want(t, http.StatusAccepted).str("id")
	}
	for _, id := range ids {
		e.waitReady(id)
	}
	// d is deleted: never listed.
	e.doWith(http.MethodDelete, "/v1/intents/"+ids["d"], `"1"`, "").want(t, http.StatusAccepted)
	eventually(t, "d to be deleted", 10*time.Second, func() bool {
		return e.do(http.MethodGet, "/v1/intents/"+ids["d"], "").status == http.StatusNotFound
	})

	names := func(q url.Values) string {
		r := e.do(http.MethodGet, "/v1/intents?"+q.Encode(), "").want(t, http.StatusOK)
		var out []string
		items, _ := r.body["items"].([]any)
		for _, it := range items {
			m, _ := it.(map[string]any)
			out = append(out, fmt.Sprint(m["name"]))
			if vars, _ := m["vars"].(map[string]any); vars["kms_key"] != "***" {
				t.Errorf("a listed intent must mask secrets: %v", vars)
			}
		}
		return strings.Join(sortStrings(out), ",")
	}
	cases := []struct {
		q    url.Values
		want string
	}{
		{url.Values{}, "a,b,c"},
		{url.Values{"dimensions[data_classification]": {"confidential"}}, "b,c"},
		{url.Values{"dimensions[data_classification]": {"confidential"}, "team": {"payments"}}, "b"},
		{url.Values{"dimensions[data_classification]": {"restricted"}}, ""},
		{url.Values{"definition": {"s3-bucket"}, "status": {"ready"}}, "a,b,c"},
		{url.Values{"status": {"failed"}}, ""},
		{url.Values{"status": {"failed", "ready"}}, "a,b,c"},
		{url.Values{"status": {"failed", "blocked"}}, ""},
		{url.Values{"team": {"billing"}}, "c"},
	}
	for _, c := range cases {
		if got := names(c.q); got != c.want {
			t.Errorf("GET /v1/intents?%s = %q, want %q", c.q.Encode(), got, c.want)
		}
	}

	// Paging: 2, then 1, then nothing more.
	p1 := e.do(http.MethodGet, "/v1/intents?limit=2", "").want(t, http.StatusOK)
	next, _ := p1.body["next"].(string)
	if items, _ := p1.body["items"].([]any); len(items) != 2 || next == "" {
		t.Fatalf("page 1: %s", p1.raw)
	}
	p2 := e.do(http.MethodGet, "/v1/intents?limit=2&after="+next, "").want(t, http.StatusOK)
	if items, _ := p2.body["items"].([]any); len(items) != 1 || p2.body["next"] != nil {
		t.Fatalf("page 2: %s", p2.raw)
	}
	e.do(http.MethodGet, "/v1/intents?limit=0", "").wantError(t, http.StatusBadRequest, "INVALID_REQUEST", "limit")
	e.do(http.MethodGet, "/v1/intents?after=nope", "").wantError(t, http.StatusBadRequest, "INVALID_REQUEST", "after")
}

func sortStrings(s []string) []string {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return s
}

// sort=recent lists the last changed first, and pages without repeating or
// missing any, also when several changed in the same microsecond.
func TestListRecentFirst(t *testing.T) {
	e := start(t)
	e.run("trellis-compiler")
	e.run("trellis-reconciler")
	body := func(name string, days int) string {
		return fmt.Sprintf(`{"definition":"s3-bucket","team":"payments","name":"%s","vars":{"retention_days":%d,"kms_key":"vault:k"}}`, name, days)
	}
	ids := map[string]string{}
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		ids[name] = e.post(body(name, 7)).want(t, http.StatusAccepted).str("id")
		e.waitReady(ids[name])
	}
	// list reads every page, limit at a time.
	list := func(query string, limit int) string {
		var out []string
		after := ""
		for range 10 {
			r := e.do(http.MethodGet, fmt.Sprintf("/v1/intents?%s&limit=%d%s", query, limit, after), "").want(t, http.StatusOK)
			items, _ := r.body["items"].([]any)
			for _, it := range items {
				m, _ := it.(map[string]any)
				out = append(out, fmt.Sprint(m["name"]))
			}
			next, _ := r.body["next"].(string)
			if next == "" {
				break
			}
			after = "&after=" + url.QueryEscape(next)
		}
		return strings.Join(out, ",")
	}
	for _, limit := range []int{100, 2, 1} {
		if got := list("sort=recent", limit); got != "e,d,c,b,a" {
			t.Errorf("sort=recent, %d a page: %s, want e,d,c,b,a", limit, got)
		}
	}

	// A change moves an intent to the front.
	e.doWith(http.MethodPut, "/v1/intents/"+ids["b"], `"1"`, body("b", 30)).want(t, http.StatusAccepted)
	e.waitGeneration(ids["b"], 2)
	if got := list("sort=recent&status=ready&status=pending&definition=s3-bucket", 2); got != "b,e,d,c,a" {
		t.Errorf("after changing b: %s, want b,e,d,c,a", got)
	}

	// Changed at the same moment: still each one once.
	e.sql(`update trellis.intents set updated_at = '2026-01-01 00:00:00.123456+00'`)
	if got := strings.Join(sortStrings(strings.Split(list("sort=recent", 2), ",")), ","); got != "a,b,c,d,e" {
		t.Errorf("changed at the same moment: %s, want each once", got)
	}

	e.do(http.MethodGet, "/v1/intents?sort=oldest", "").wantError(t, http.StatusBadRequest, "INVALID_REQUEST", "sort")
	// A cursor belongs to its sort.
	e.do(http.MethodGet, "/v1/intents?sort=recent&after="+ids["a"], "").wantError(t, http.StatusBadRequest, "INVALID_REQUEST", "after")
}
