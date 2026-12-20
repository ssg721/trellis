package e2e

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ssg721/trellis/provider/aws/awstest"
)

// serveAWS runs the AWS provider as its own program, signed in to account,
// against a stand-in for AWS. Reconcilers started after it use it.
func (e *env) serveAWS(account string) *awstest.Cloud {
	e.t.Helper()
	cloud := awstest.New()
	srv := httptest.NewServer(cloud)
	e.t.Cleanup(srv.Close)
	addr := freeAddr(e.t)
	e.run("trellis-provider-aws", "TRELLIS_PROVIDER_ADDR="+addr, "AWS_ENDPOINT_URL="+srv.URL,
		"AWS_ACCESS_KEY_ID=AKIA"+account, "AWS_SECRET_ACCESS_KEY=s", "AWS_SESSION_TOKEN=", "AWS_PROFILE=",
		"AWS_CONFIG_FILE=/nonexistent", "AWS_SHARED_CREDENTIALS_FILE=/nonexistent")
	e.extra = append(e.extra, "TRELLIS_PROVIDERS=aws=http://"+addr)
	return cloud
}

// inAWS lists what exists, by id.
func inAWS(c *awstest.Cloud) map[string]awstest.Resource {
	out := map[string]awstest.Resource{}
	c.With(func(all map[string]*awstest.Resource) {
		for _, r := range all {
			seen := *r
			seen.Properties = maps.Clone(r.Properties) // the stand-in goes on changing its own
			out[strings.TrimPrefix(r.Type, "AWS::S3::")+" "+r.ID] = seen
		}
	})
	return out
}

// An intent through the AWS provider: created, changed, refused, deleted.
func TestAWSJourney(t *testing.T) {
	e, mapPath := startBuckets(t)
	writeMap(t, mapPath, placementMap("aws", rule("env-fake-1", "payments", "", "111111111111", "us-east-1")))
	cloud := e.serveAWS("111111111111")
	cloud.FailNext("CREATE", "Throttling") // AWS gives a failed request's token the same failure again: a retry needs a new one
	cloud.Put(awstest.Resource{Type: "AWS::S3::Bucket", ID: "taken-invoices-us-east-1", Account: "999999999999"})
	e.run("trellis-reconciler")

	id := e.post(ledgerBuckets).want(t, http.StatusAccepted).str("id")
	out := e.waitReady(id).body["outputs"].(map[string]any)
	if arns := out["bucket_arns"].(map[string]any); arns["invoices"] != "arn:aws:s3:::ledger-invoices-us-east-1" || out["log_bucket_arn"] != "arn:aws:s3:::payments-logs" {
		t.Errorf("outputs: %v", out)
	}
	have := inAWS(cloud)
	if len(have) != 4 || have["BucketPolicy payments-logs"].ID == "" || have["Bucket ledger-invoices-us-east-1"].ID == "" {
		t.Fatalf("in AWS: %v", have)
	}

	body := buckets{team: "payments", name: "ledger", buckets: `{"invoices":{"retention_days":7}}`}.body()
	e.doWith(http.MethodPut, "/v1/intents/"+id, `"1"`, body).want(t, http.StatusAccepted)
	e.waitGeneration(id, 2)
	rules := inAWS(cloud)["Bucket ledger-invoices-us-east-1"].Properties["LifecycleConfiguration"].(map[string]any)["Rules"].([]any)
	if days := rules[0].(map[string]any)["ExpirationInDays"]; days != 7.0 {
		t.Errorf("retention is %v days, want 7", days)
	}

	// Deleted by hand, then changed: it is made again.
	cloud.With(func(all map[string]*awstest.Resource) { delete(all, "AWS::S3::Bucket ledger-invoices-us-east-1") })
	e.doWith(http.MethodPut, "/v1/intents/"+id, `"2"`, strings.Replace(body, `"retention_days":7`, `"retention_days":8`, 1)).want(t, http.StatusAccepted)
	e.waitGeneration(id, 3)
	if inAWS(cloud)["Bucket ledger-invoices-us-east-1"].ID == "" {
		t.Error("the bucket wasn't made again")
	}

	// Somebody else's bucket has the name: stop, and say so.
	other := e.post(buckets{team: "payments", name: "taken"}.body()).want(t, http.StatusAccepted).str("id")
	if r := e.waitStatus(other, "blocked"); !strings.Contains(r.raw, "RESOURCE_ALREADY_EXISTS") {
		t.Errorf("want the reason: %s", r.raw)
	}
	for _, x := range []string{other, id} { // other uses id's log bucket, so it goes first
		etag := map[string]string{other: `"1"`, id: `"3"`}[x]
		e.doWith(http.MethodDelete, "/v1/intents/"+x, etag, "").want(t, http.StatusAccepted)
		eventually(t, "the intent to be gone", 20*time.Second, func() bool {
			return e.do(http.MethodGet, "/v1/intents/"+x, "").status == http.StatusNotFound
		})
	}
	if have := inAWS(cloud); len(have) != 1 || have["Bucket taken-invoices-us-east-1"].Account != "999999999999" {
		t.Errorf("only the other account's bucket should be left: %v", have)
	}
}

// AWS takes a while, and AWS picks the bucket's name, so nothing but the
// first create's own answer can find it. Changing or deleting the intent
// meanwhile, or a crash, must not leave a bucket nobody knows about.
func TestAWSNeverLosesABucket(t *testing.T) {
	for _, then := range []string{"change", "delete", "crash and delete"} {
		t.Run(then, func(t *testing.T) {
			t.Parallel()
			e := start(t)
			cloud := e.serveAWS("000000000000")
			cloud.Takes = 2 * time.Second
			rec := e.run("trellis-reconciler")
			id := e.post(ledger).want(t, http.StatusAccepted).str("id")
			eventually(t, "the create to reach AWS", 10*time.Second, func() bool { return len(cloud.Operations()) == 1 })
			if then == "crash and delete" {
				rec.kill()
			}
			if then == "change" {
				e.doWith(http.MethodPut, "/v1/intents/"+id, `"1"`, strings.Replace(ledger, `"retention_days":30`, `"retention_days":7`, 1)).want(t, http.StatusAccepted)
				eventually(t, "the change to be applied", 40*time.Second, func() bool {
					return e.do(http.MethodGet, "/v1/intents/"+id, "").str("status") == "ready"
				})
				if got := strings.Join(cloud.Operations(), ", "); got != "CREATE AWS::S3::Bucket, UPDATE AWS::S3::Bucket" {
					t.Errorf("want one bucket made and changed, got %s", got)
				}
				return
			}
			e.doWith(http.MethodDelete, "/v1/intents/"+id, `"1"`, "").want(t, http.StatusAccepted)
			if then == "crash and delete" {
				e.run("trellis-reconciler")
			}
			eventually(t, "the intent to be gone", 40*time.Second, func() bool {
				return e.do(http.MethodGet, "/v1/intents/"+id, "").status == http.StatusNotFound
			})
			time.Sleep(2500 * time.Millisecond) // long enough for a forgotten create to finish
			if left := inAWS(cloud); len(left) != 0 {
				t.Errorf("left in AWS: %v", left)
			}
		})
	}
}

// Signed in to another account, the provider makes nothing, says why, and the
// intent can still be deleted.
func TestAWSWrongAccount(t *testing.T) {
	e := start(t)
	cloud := e.serveAWS("999999999999")
	e.run("trellis-reconciler")
	id := e.post(ledger).want(t, http.StatusAccepted).str("id")
	if r := e.waitStatus(id, "blocked"); !strings.Contains(r.raw, "AWS_WRONG_ACCOUNT") {
		t.Errorf("want the reason: %s", r.raw)
	}
	e.doWith(http.MethodDelete, "/v1/intents/"+id, `"1"`, "").want(t, http.StatusAccepted)
	eventually(t, "the intent to be gone", 20*time.Second, func() bool {
		return e.do(http.MethodGet, "/v1/intents/"+id, "").status == http.StatusNotFound
	})
	if got := cloud.Operations(); len(got) != 0 {
		t.Errorf("asked of AWS: %v", got)
	}
}

// A DNS record goes through its own handler: made, changed, and deleted
// while Route 53 is still spreading another change.
func TestAWSDNSRecord(t *testing.T) {
	e := newEnv(t, filepath.Join(repoRoot, "test/intents/dns-record.yaml")).serve()
	cloud := e.serveAWS("000000000000")
	cloud.AddZone("Z1", "000000000000", "example.com")
	cloud.Takes = time.Second
	e.run("trellis-reconciler")
	body := func(name, address string) string {
		return `{"definition":"dns-record","team":"payments","name":"` + name + `","vars":{"host":"ledger","address":"` + address + `"}}`
	}
	id := e.post(body("one", "10.0.0.1")).want(t, http.StatusAccepted).str("id")
	if out := e.waitReady(id).body["outputs"].(map[string]any); out["fqdn"] != "ledger.example.com" {
		t.Errorf("outputs: %v", out)
	}
	e.doWith(http.MethodPut, "/v1/intents/"+id, `"1"`, body("one", "10.0.0.2")).want(t, http.StatusAccepted)
	e.waitGeneration(id, 2)

	// The same name for somebody else: refused, and deleting that intent
	// leaves the first one's record alone.
	other := e.post(body("two", "10.0.0.3")).want(t, http.StatusAccepted).str("id")
	if r := e.waitStatus(other, "blocked"); !strings.Contains(r.raw, "RESOURCE_ALREADY_EXISTS") {
		t.Errorf("want the reason: %s", r.raw)
	}
	gone := func(id, etag string) {
		e.doWith(http.MethodDelete, "/v1/intents/"+id, etag, "").want(t, http.StatusAccepted)
		eventually(t, "the intent to be gone", 20*time.Second, func() bool {
			return e.do(http.MethodGet, "/v1/intents/"+id, "").status == http.StatusNotFound
		})
	}
	gone(other, `"1"`)
	if got := strings.Join(cloud.Records("Z1"), "; "); got != "A ledger.example.com. 10.0.0.2" {
		t.Errorf("records: %s", got)
	}
	n := len(cloud.DNSChanges())
	e.doWith(http.MethodPut, "/v1/intents/"+id, `"2"`, body("one", "10.0.0.4")).want(t, http.StatusAccepted)
	eventually(t, "the change to reach Route 53", 10*time.Second, func() bool { return len(cloud.DNSChanges()) > n })
	gone(id, `"3"`)
	if got := cloud.Records("Z1"); len(got) != 0 {
		t.Errorf("left in the zone: %v", got)
	}
}
