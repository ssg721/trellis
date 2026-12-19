package e2e

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// placementMap is a mapping file for org/placement-resolver@1.
func placementMap(version string, rules ...string) string {
	return "resolver: org/placement-resolver@1\nversion: \"" + version + "\"\nrules:\n" + strings.Join(rules, "")
}

func rule(env, domain, role, account, region string) string {
	match := fmt.Sprintf("environment: %s, domain: %s", env, domain)
	if role != "" {
		match += ", role: " + role
	}
	return fmt.Sprintf("  - match: { %s }\n    provider: aws\n    target: { account: \"%s\", region: %s }\n", match, account, region)
}

// Each domain's buckets go to its account; its access logs to its logging
// account, in the same region (S3 writes logs only within a region).
var baseRules = []string{
	rule("env-fake-1", "payments", "", "111111111111", "local-1"),
	rule("env-fake-1", "payments", "logs", "222222222222", "local-1"),
	rule("env-fake-1", "search", "", "333333333333", "local-1"),
	rule("env-fake-1", "search", "logs", "444444444444", "local-1"),
}

// writeMap replaces the mapping file atomically, as a deploy would.
func writeMap(t *testing.T, path, content string) {
	t.Helper()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// startPlaced starts all programs with s3-buckets loaded and a mapping file.
func startPlaced(t *testing.T) (*env, string) {
	t.Helper()
	e, mapPath := startBuckets(t)
	e.run("trellis-compiler")
	e.run("trellis-reconciler")
	return e, mapPath
}

func placedBody(team, name, domain, logBucket, overrides string) string {
	return buckets{team: team, name: name, domain: domain, logBucket: logBucket, overrides: overrides}.body()
}

// accounts lists "type=account" for every fake resource, sorted.
func (e *env) accounts() string {
	return e.sql(`select coalesce(string_agg(type || '=' || (target ->> 'account'), ',' order by type, target ->> 'account'), '') from fake_cloud.resources`)
}

// One intent's two roles land in two accounts.
func TestRolesLandInTwoAccounts(t *testing.T) {
	e, _ := startPlaced(t)
	id := e.post(placedBody("payments", "ledger", "payments", "core-logs", "")).want(t, http.StatusAccepted).str("id")
	r := e.waitReady(id)
	if got := e.accounts(); got != "AWS::S3::Bucket=111111111111,AWS::S3::Bucket=222222222222,AWS::S3::BucketPolicy=222222222222" {
		t.Fatalf("accounts: %s", got)
	}
	// ${resolved.data.region} reached the bucket's name; the resolver's version is frozen with the target.
	if got := e.sql(`select properties ->> 'BucketName' from fake_cloud.resources where target ->> 'account' = '111111111111'`); got != "ledger-invoices-local-1" {
		t.Errorf("bucket name: %s", got)
	}
	if got := e.sql(`select resolved -> 'logs' ->> 'resolver_version' from trellis.intents`); got != "org/placement-resolver@1+v1" {
		t.Errorf("resolver version: %s", got)
	}
	// The intent never shows targets; operators find resources by placement.
	if strings.Contains(r.raw, "111111111111") || strings.Contains(r.raw, "222222222222") {
		t.Errorf("an intent must not show account ids: %s", r.raw)
	}
	res := e.do(http.MethodGet, "/v1/resources?dimensions[domain]=payments", "").want(t, http.StatusOK)
	if items, _ := res.body["items"].([]any); len(items) != 3 {
		t.Errorf("resources by domain: %s", res.raw)
	}

	// placement_overrides moves one role: the logs go to search's logging account.
	o := e.post(placedBody("payments", "other", "payments", "edge-logs", `{"logs":{"domain":"search"}}`)).want(t, http.StatusAccepted).str("id")
	e.waitReady(o)
	if got := e.sql(`select string_agg(type || '=' || (target ->> 'account'), ',' order by type, target ->> 'account') from trellis.node n
	                 join trellis.node_membership m using (graph_id, node_id) where m.intent_id = '` + o + `' and upper_inf(n.version)`); got != "AWS::S3::Bucket=111111111111,AWS::S3::Bucket=444444444444,AWS::S3::BucketPolicy=444444444444" {
		t.Errorf("with a logs override: %s", got)
	}
	// Placement can't change after creation.
	e.doWith(http.MethodPut, "/v1/intents/"+id, `"1"`, placedBody("payments", "ledger", "search", "core-logs", "")).
		wantError(t, http.StatusBadRequest, "IMMUTABLE_FIELD", "vars.domain")
	e.post(placedBody("payments", "bad", "payments", "core-logs", `{"db":{"domain":"search"}}`)).
		wantError(t, http.StatusBadRequest, "INVALID_REQUEST")
}

// The same share key in two accounts gives two resources.
func TestSameKeyTwoAccounts(t *testing.T) {
	e, _ := startPlaced(t)
	a := e.post(placedBody("payments", "a", "payments", "core-logs", "")).want(t, http.StatusAccepted).str("id")
	b := e.post(placedBody("search", "b", "search", "core-logs", "")).want(t, http.StatusAccepted).str("id")
	c := e.post(placedBody("payments", "c", "payments", "core-logs", "")).want(t, http.StatusAccepted).str("id")
	for _, id := range []string{a, b, c} {
		e.waitReady(id)
	}
	if got := e.sql(`select string_agg(target ->> 'account', ',' order by target ->> 'account') from fake_cloud.resources
	                 where ` + logBucketRow("core-logs")); got != "222222222222,444444444444" {
		t.Fatalf("log buckets named core-logs: %s, want one per logging account", got)
	}
	// In the same account, the same key is shared.
	if got := e.sql(`select count(*) from trellis.node_membership m join trellis.node n using (graph_id, node_id)
	                 where m.resource_name = 'logs' and n.target ->> 'account' = '222222222222' and upper_inf(n.version)`); got != "2" {
		t.Errorf("members of payments' core-logs bucket: %s, want 2", got)
	}
}

// Remapping a domain changes only new intents.
func TestRemapOnlyNewIntents(t *testing.T) {
	e, mapPath := startPlaced(t)
	a := e.post(placedBody("payments", "a", "payments", "core-logs", "")).want(t, http.StatusAccepted).str("id")
	e.waitReady(a)

	// payments moves to a new account.
	moved := append([]string{rule("env-fake-1", "payments", "", "555555555555", "local-2")}, baseRules[1:]...)
	writeMap(t, mapPath, placementMap("v2", moved...))

	b := e.post(placedBody("payments", "b", "payments", "core-logs", "")).want(t, http.StatusAccepted).str("id")
	e.waitReady(b)
	bucketAccount := func(id string) string {
		return e.sql(`select n.target ->> 'account' from trellis.node n join trellis.node_membership m using (graph_id, node_id)
		              where m.intent_id = '` + id + `' and m.resource_name = 'bucket_invoices' and upper_inf(n.version)`)
	}
	if got := bucketAccount(b); got != "555555555555" {
		t.Errorf("a new intent after the remap: %s, want 555555555555", got)
	}
	// The old intent stays where it was, even when its spec changes.
	e.doWith(http.MethodPut, "/v1/intents/"+a, `"1"`, strings.Replace(placedBody("payments", "a", "payments", "core-logs", ""), `"retention_days":30`, `"retention_days":31`, 1)).
		want(t, http.StatusAccepted)
	e.waitGeneration(a, 2)
	if got := bucketAccount(a); got != "111111111111" {
		t.Errorf("the old intent moved: %s", got)
	}
	if got := e.sql(`select resolved -> 'data' ->> 'resolver_version' from trellis.intents where id = '` + a + `'`); got != "org/placement-resolver@1+v1" {
		t.Errorf("the old intent's resolver version: %s", got)
	}
}

// Placement problems found while compiling show on the intent and clear
// after a fix and /retries.
func TestNotMappedAndNotAllowed(t *testing.T) {
	e, mapPath := startPlaced(t)

	id := e.post(placedBody("payments", "x", "risk", "core-logs", "")).want(t, http.StatusAccepted).str("id")
	r := e.waitStatus(id, "blocked")
	if errs := strings.Join(intentErrors(r), ","); errs != "action_required/PLACEMENT_NOT_MAPPED" {
		t.Fatalf("errors: %s", errs)
	}
	writeMap(t, mapPath, placementMap("v2", append(baseRules, rule("env-fake-1", "risk", "", "666666666666", "local-1"),
		rule("env-fake-1", "risk", "logs", "666666666666", "local-1"))...))
	e.retry(id)
	e.waitReady(id)

	// billing may use payments' bucket account, not its logging account.
	e.sql(`insert into trellis.team_targets (team, target) values ('billing', '{"account": "111111111111"}')`)
	b := e.post(placedBody("billing", "b", "payments", "core-logs", "")).want(t, http.StatusAccepted).str("id")
	r = e.waitStatus(b, "blocked")
	if errs := strings.Join(intentErrors(r), ","); errs != "action_required/TARGET_NOT_ALLOWED" {
		t.Fatalf("errors: %s", errs)
	}
	time.Sleep(300 * time.Millisecond)
	if got := e.sql(`select count(*) from trellis.node_membership where intent_id = '` + b + `'`); got != "0" {
		t.Fatalf("nothing may be placed outside the allowlist: %s", got)
	}
	e.sql(`insert into trellis.team_targets (team, target) values ('billing', '{"account": "222222222222"}')`)
	e.retry(b)
	e.waitReady(b)
}
