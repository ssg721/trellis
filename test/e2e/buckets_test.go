package e2e

import (
	"fmt"
	"path/filepath"
	"testing"
)

// buckets is one s3-buckets intent: a service's buckets and the shared log
// bucket they write to. Zero fields take the defaults below.
type buckets struct {
	team, name string
	domain     string // domain; default payments
	buckets    string // the buckets var as JSON; default one bucket, invoices
	logBucket  string // default payments-logs
	logDays    int    // log_retention_days; 0 leaves the default (90)
	overrides  string // placement_overrides as JSON, if any
	version    string // a "version" field, if any
}

func (b buckets) body() string {
	if b.domain == "" {
		b.domain = "payments"
	}
	if b.buckets == "" {
		b.buckets = `{"invoices":{"retention_days":30}}`
	}
	if b.logBucket == "" {
		b.logBucket = "payments-logs"
	}
	extra := ""
	if b.logDays != 0 {
		extra += fmt.Sprintf(`,"log_retention_days":%d`, b.logDays)
	}
	if b.overrides != "" {
		extra += `,"placement_overrides":` + b.overrides
	}
	version := ""
	if b.version != "" {
		version = `"version":` + b.version + `,`
	}
	return fmt.Sprintf(`{"definition":"s3-buckets",%s"team":"%s","name":"%s","vars":{"environment":"env-fake-1",`+
		`"domain":"%s","service":"%s","buckets":%s,"log_bucket":"%s"%s}}`,
		version, b.team, b.name, b.domain, b.name, b.buckets, b.logBucket, extra)
}

// ledgerBuckets is the ledger service's buckets in payments.
var ledgerBuckets = buckets{team: "payments", name: "ledger"}.body()

// startBuckets starts trellis-api with s3-bucket and s3-buckets loaded and
// a placement map in force (baseRules). Tests start the compiler and the
// reconciler they need; both get the map too. It returns the map's path.
func startBuckets(t *testing.T) (*env, string) {
	t.Helper()
	mapPath := filepath.Join(t.TempDir(), "placement-map.yaml")
	writeMap(t, mapPath, placementMap("v1", baseRules...))
	e := newEnv(t, filepath.Join(repoRoot, "test/intents/s3-bucket.yaml"))
	e.load("s3-buckets")
	e.extra = []string{"TRELLIS_PLACEMENT_MAP=" + mapPath}
	return e.serve(), mapPath
}

// fakeTypes lists the type of every resource in the fake cloud, sorted.
func (e *env) fakeTypes() string {
	return e.sql(`select coalesce(string_agg(type, ',' order by type), '') from fake_cloud.resources`)
}

// logBucketRow is the fake cloud's filter for the shared log bucket named name.
func logBucketRow(name string) string {
	return `type = 'AWS::S3::Bucket' and properties ->> 'BucketName' = '` + name + `'`
}
