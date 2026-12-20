// Package e2e holds one exit-check test per implementation step. Each runs
// the real programs against a fresh Postgres named by TRELLIS_TEST_DB_URL.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ssg721/trellis/internal/testdb"
	"github.com/ssg721/trellis/provider/fake"
)

var (
	binDir   string
	repoRoot string
)

// TestMain builds the programs once.
func TestMain(m *testing.M) {
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		fmt.Fprintln(os.Stderr, "go env GOMOD:", err)
		os.Exit(1)
	}
	repoRoot = filepath.Dir(strings.TrimSpace(string(out)))
	binDir, err = os.MkdirTemp("", "trellis-e2e-bin")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	build := exec.Command("go", "build", "-tags", "testintents", "-o", binDir+"/", "./cmd/...")
	build.Dir, build.Stdout, build.Stderr = repoRoot, os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build:", err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(binDir)
	os.Exit(code)
}

// env is one test's world: a fresh database and a running trellis-api.
type env struct {
	t     *testing.T
	dbURL string
	base  string
	extra []string // environment for every program this test starts
}

func start(t *testing.T) *env {
	t.Helper()
	return newEnv(t, filepath.Join(repoRoot, "test/intents/s3-bucket.yaml")).serve()
}

// newEnv creates a fresh database and loads one template into it.
func newEnv(t *testing.T, template string) *env {
	t.Helper()
	dbURL, pool := testdb.New(t)
	// The fake cloud's tables, so a test can plant faults before any
	// provider starts.
	if _, err := pool.Exec(context.Background(), fake.Schema); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, dbURL: dbURL}
	if code, out := e.template("load", template); code != 0 {
		t.Fatalf("load %s: exit %d\n%s", template, code, out)
	}
	return e
}

// proc is one running Trellis program.
type proc struct {
	cmd  *exec.Cmd
	logs *bytes.Buffer
}

// run starts a program on e's database. It is stopped when the test ends,
// and its logs are shown if the test failed.
func (e *env) run(name string, extraEnv ...string) *proc {
	t := e.t
	t.Helper()
	ownProvider := strings.Contains(strings.Join(append(e.extra, extraEnv...), " "), "TRELLIS_PROVIDERS=")
	if name == "trellis-reconciler" && !ownProvider && os.Getenv("TRELLIS_E2E_PROVIDER") == "separate" {
		// Every exit check must also pass with the fake as its own program.
		extraEnv = append(extraEnv, "TRELLIS_PROVIDERS=aws="+e.serveProvider(extraEnv...))
	}
	p := &proc{logs: &bytes.Buffer{}}
	p.cmd = exec.Command(filepath.Join(binDir, name))
	p.cmd.Env = append(append(append(os.Environ(), "TRELLIS_DB_URL="+e.dbURL, "TRELLIS_POLL_INTERVAL=50ms"), e.extra...), extraEnv...)
	p.cmd.Stdout, p.cmd.Stderr = p.logs, p.logs
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.stop()
		if t.Failed() {
			t.Logf("%s logs:\n%s", name, p.logs.String())
		}
	})
	return p
}

// stop ends the program cleanly (SIGINT); kill ends it at once (SIGKILL).
func (p *proc) stop() {
	if p.cmd.ProcessState == nil {
		_ = p.cmd.Process.Signal(os.Interrupt)
		_ = p.cmd.Wait()
	}
}

func (p *proc) kill() {
	_ = p.cmd.Process.Kill()
	_ = p.cmd.Wait()
}

// serve starts trellis-api on e's database and waits until it answers.
func (e *env) serve() *env {
	t := e.t
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	e.base = "http://" + addr
	e.run("trellis-api", "TRELLIS_API_ADDR="+addr)
	for i := 0; ; i++ {
		resp, err := http.Get(e.base + "/healthz")
		if err == nil {
			resp.Body.Close()
			return e
		}
		if i > 100 {
			t.Fatalf("trellis-api did not start: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// template runs trellis-template and returns its exit code and output.
func (e *env) template(args ...string) (int, string) {
	e.t.Helper()
	cmd := exec.Command(filepath.Join(binDir, "trellis-template"), args...)
	cmd.Env = append(os.Environ(), "TRELLIS_DB_URL="+e.dbURL)
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), string(out)
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return 0, string(out)
}

// writeTemplate writes s3-bucket.yaml with replacements applied.
func writeTemplate(t *testing.T, pairs ...string) string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(repoRoot, "test/intents/s3-bucket.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	s := strings.NewReplacer(pairs...).Replace(string(src))
	p := filepath.Join(t.TempDir(), "s3-bucket.yaml")
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

type response struct {
	status int
	header http.Header
	body   map[string]any
	raw    string
}

func (e *env) do(method, path, body string) response {
	e.t.Helper()
	return e.doWith(method, path, "", body)
}

// doWith sends a request with an If-Match header ("" sends none).
func (e *env) doWith(method, path, ifMatch, body string) response {
	e.t.Helper()
	req, err := http.NewRequest(method, e.base+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	r := response{status: resp.StatusCode, header: resp.Header, raw: string(raw)}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	_ = dec.Decode(&r.body)
	return r
}

func (e *env) post(body string) response { return e.do(http.MethodPost, "/v1/intents", body) }

func (r response) want(t *testing.T, status int) response {
	t.Helper()
	if r.status != status {
		t.Fatalf("status %d, want %d: %s", r.status, status, r.raw)
	}
	return r
}

func (r response) str(key string) string { s, _ := r.body[key].(string); return s }

func (r response) vars() map[string]any { v, _ := r.body["vars"].(map[string]any); return v }

// errorFields returns the error code and the fields its details name.
func (r response) errorFields() (string, []string) {
	e, _ := r.body["error"].(map[string]any)
	code, _ := e["code"].(string)
	var fields []string
	ds, _ := e["details"].([]any)
	for _, d := range ds {
		m, _ := d.(map[string]any)
		f, _ := m["field"].(string)
		fields = append(fields, f)
	}
	return code, fields
}

func (r response) wantError(t *testing.T, status int, code string, fields ...string) {
	t.Helper()
	r.want(t, status)
	gotCode, gotFields := r.errorFields()
	if gotCode != code {
		t.Fatalf("code %s, want %s: %s", gotCode, code, r.raw)
	}
	for _, f := range fields {
		found := false
		for _, g := range gotFields {
			found = found || g == f
		}
		if !found {
			t.Fatalf("details name %v, want %q among them: %s", gotFields, f, r.raw)
		}
	}
}

const ledger = `{"definition":"s3-bucket","version":2,"team":"payments","name":"ledger-logs",
  "vars":{"retention_days":30,"kms_key":"vault:secret/data/payments/kms#key"}}`

// POST gives 202 with Location and ETag, generations
// 1/0/0; GET returns the same vars.
func TestCreateAndGet(t *testing.T) {
	e := start(t)
	r := e.post(ledger).want(t, http.StatusAccepted)
	id := r.str("id")
	if loc := r.header.Get("Location"); loc != "/v1/intents/"+id {
		t.Errorf("Location %q", loc)
	}
	if et := r.header.Get("ETag"); et != `"1"` {
		t.Errorf("ETag %q", et)
	}
	// The graph commit happens in the request.
	for k, want := range map[string]string{"revision": "1"} {
		if got := fmt.Sprint(r.body[k]); got != want {
			t.Errorf("%s = %s, want %s", k, got, want)
		}
	}
	if r.str("status") != "provisioning" || r.str("status") == "ready" || r.body["outputs"] != nil {
		t.Errorf("new intent: %s", r.raw)
	}

	g := e.do(http.MethodGet, "/v1/intents/"+id, "").want(t, http.StatusOK)
	if g.header.Get("ETag") != `"1"` {
		t.Errorf("GET ETag %q", g.header.Get("ETag"))
	}
	wantVars := map[string]string{"retention_days": "30", "data_classification": "internal", "kms_key": "***"}
	for k, want := range wantVars {
		if got := fmt.Sprint(g.vars()[k]); got != want {
			t.Errorf("GET vars.%s = %s, want %s", k, got, want)
		}
		if got := fmt.Sprint(r.vars()[k]); got != want {
			t.Errorf("POST vars.%s = %s, want %s", k, got, want)
		}
	}
	for _, field := range []string{"dimensions", "ready", "generation", "compiled_generation", "realized_generation"} {
		if _, exists := g.body[field]; exists {
			t.Errorf("internal field %s exposed", field)
		}
	}
	if g.str("message") == "" {
		t.Error("missing progress message")
	}

}

// An exact repeat gives 200 and the same intent. Key order,
// whitespace, a left-out default and 30.0 for 30 don't make it different.
func TestDuplicates(t *testing.T) {
	e := start(t)
	id := e.post(ledger).want(t, http.StatusAccepted).str("id")
	repeats := map[string]string{
		"exact":               ledger,
		"key order":           `{"vars":{"kms_key":"vault:secret/data/payments/kms#key","retention_days":30},"name":"ledger-logs","team":"payments","version":2,"definition":"s3-bucket"}`,
		"whitespace":          "  {\n\"definition\" : \"s3-bucket\", \"version\":2,\"team\":\"payments\",\"name\":\"ledger-logs\",\"vars\":{ \"retention_days\" : 30 ,\"kms_key\":\"vault:secret/data/payments/kms#key\"}}\n",
		"default sent":        `{"definition":"s3-bucket","version":2,"team":"payments","name":"ledger-logs","vars":{"retention_days":30,"data_classification":"internal","kms_key":"vault:secret/data/payments/kms#key"}}`,
		"30.0":                `{"definition":"s3-bucket","version":2,"team":"payments","name":"ledger-logs","vars":{"retention_days":30.0,"kms_key":"vault:secret/data/payments/kms#key"}}`,
		"3e1 and version 2.0": `{"definition":"s3-bucket","version":2.0,"team":"payments","name":"ledger-logs","vars":{"retention_days":3e1,"kms_key":"vault:secret/data/payments/kms#key"}}`,
		"no version":          `{"definition":"s3-bucket","team":"payments","name":"ledger-logs","vars":{"retention_days":30,"kms_key":"vault:secret/data/payments/kms#key"}}`,
	}
	for name, body := range repeats {
		t.Run(name, func(t *testing.T) {
			r := e.post(body).want(t, http.StatusOK)
			if r.str("id") != id || r.header.Get("ETag") != `"1"` {
				t.Errorf("got intent %s, want %s", r.str("id"), id)
			}
			if r.header.Get("Location") != "" {
				t.Errorf("a repeat must not send Location")
			}
		})
	}
}

// The same team and name with a different body gives 409,
// naming the vars that differ.
func TestNameConflict(t *testing.T) {
	e := start(t)
	e.post(ledger).want(t, http.StatusAccepted)
	e.post(strings.Replace(ledger, `"retention_days":30`, `"retention_days":31`, 1)).
		wantError(t, http.StatusConflict, "NAME_CONFLICT", "vars.retention_days")
	e.post(strings.Replace(ledger, `"retention_days":30`, `"retention_days":30,"data_classification":"confidential"`, 1)).
		wantError(t, http.StatusConflict, "NAME_CONFLICT", "vars.data_classification")
	// Another team may use the same name.
	e.post(strings.Replace(ledger, `"payments"`, `"billing"`, 1)).want(t, http.StatusAccepted)
}

// No version stores the latest active one as a number. A new
// intent on a deprecated version gets 400; a retry of an existing one 200.
func TestVersions(t *testing.T) {
	e := start(t)
	r := e.post(`{"definition":"s3-bucket","team":"payments","name":"latest","vars":{"retention_days":7,"kms_key":"vault:k"}}`).
		want(t, http.StatusAccepted)
	if v, ok := r.body["version"].(json.Number); !ok || v.String() != "2" {
		t.Errorf("version %v (%T), want the number 2", r.body["version"], r.body["version"])
	}

	// Status only moves forward, so this part needs its own catalog: load
	// version 1 as active, create an intent on it, then deprecate version 1.
	e2 := newEnv(t, writeTemplate(t, "status: deprecated", "status: active")).serve()
	v1 := `{"definition":"s3-bucket","version":1,"team":"payments","name":"old","vars":{"retention_days":5}}`
	id := e2.post(v1).want(t, http.StatusAccepted).str("id")
	if code, out := e2.template("load", filepath.Join(repoRoot, "test/intents/s3-bucket.yaml")); code != 0 {
		t.Fatalf("deprecate v1: %s", out)
	}
	if r := e2.post(v1).want(t, http.StatusOK); r.str("id") != id {
		t.Errorf("retry after deprecation gave %s, want %s", r.str("id"), id)
	}
	e2.post(strings.Replace(v1, `"old"`, `"new"`, 1)).wantError(t, http.StatusBadRequest, "DEFINITION_DEPRECATED", "version")

	e.post(`{"definition":"s3-bucket","version":9,"team":"a","name":"b","vars":{}}`).wantError(t, http.StatusBadRequest, "INVALID_REQUEST", "version")
	e.post(`{"definition":"no-such-type","team":"a","name":"b","vars":{}}`).wantError(t, http.StatusBadRequest, "INVALID_REQUEST", "definition")
}

// Unknown, mistyped or missing vars give 400 naming the var.
// resources, placement and env in a request are refused.
func TestInvalidRequests(t *testing.T) {
	e := start(t)
	cases := []struct {
		name, body string
		field      string
	}{
		{"unknown var", `{"definition":"s3-bucket","version":2,"team":"p","name":"n","vars":{"retention_days":1,"kms_key":"vault:k","colour":"red"}}`, "vars.colour"},
		{"mistyped var", `{"definition":"s3-bucket","version":2,"team":"p","name":"n","vars":{"retention_days":"30","kms_key":"vault:k"}}`, "vars.retention_days"},
		{"fractional integer", `{"definition":"s3-bucket","version":2,"team":"p","name":"n","vars":{"retention_days":30.5,"kms_key":"vault:k"}}`, "vars.retention_days"},
		{"missing var", `{"definition":"s3-bucket","version":2,"team":"p","name":"n","vars":{"kms_key":"vault:k"}}`, "vars.retention_days"},
		{"below minimum", `{"definition":"s3-bucket","version":2,"team":"p","name":"n","vars":{"retention_days":0,"kms_key":"vault:k"}}`, "vars.retention_days"},
		{"resources", `{"definition":"s3-bucket","version":2,"team":"p","name":"n","vars":{"retention_days":1,"kms_key":"vault:k"},"resources":{}}`, "resources"},
		{"placement", `{"definition":"s3-bucket","version":2,"team":"p","name":"n","vars":{"retention_days":1,"kms_key":"vault:k"},"placement":{}}`, "placement"},
		{"env", `{"definition":"s3-bucket","version":2,"team":"p","name":"n","vars":{"retention_days":1,"kms_key":"vault:k"},"env":{}}`, "env"},
		{"missing team", `{"definition":"s3-bucket","version":2,"name":"n","vars":{}}`, "team"},
		{"bad team", `{"definition":"s3-bucket","version":2,"team":"Payments!","name":"n","vars":{}}`, "team"},
		{"version 0", `{"definition":"s3-bucket","version":0,"team":"p","name":"n","vars":{}}`, "version"},
		{"vars not an object", `{"definition":"s3-bucket","version":2,"team":"p","name":"n","vars":[]}`, "vars"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e.post(c.body).wantError(t, http.StatusBadRequest, "INVALID_REQUEST", c.field)
		})
	}
	e.post(`{not json`).wantError(t, http.StatusBadRequest, "INVALID_REQUEST")
	e.post(ledger+`{}`).wantError(t, http.StatusBadRequest, "INVALID_REQUEST")
}

// A secret var accepts only a vault reference, and GET masks it.
// Also: large numbers keep every digit.
func TestSecretsAndDigits(t *testing.T) {
	e := start(t)
	e.post(strings.Replace(ledger, "vault:secret/data/payments/kms#key", "plain-text-key", 1)).
		wantError(t, http.StatusBadRequest, "INVALID_REQUEST", "vars.kms_key")
	r := e.post(strings.Replace(ledger, `"retention_days":30`, `"retention_days":12345678901234567890.0`, 1)).want(t, http.StatusAccepted)
	g := e.do(http.MethodGet, "/v1/intents/"+r.str("id"), "").want(t, http.StatusOK)
	if !strings.Contains(g.raw, `"retention_days":12345678901234567890`) || strings.Contains(g.raw, "vault:") {
		t.Errorf("GET: %s", g.raw)
	}
}

// An unknown id gives 404; a malformed one 400 (the spec's MalformedPath).
func TestUnknownIDs(t *testing.T) {
	e := start(t)
	e.do(http.MethodGet, "/v1/intents/3f1e8a52-9a1b-4c7e-9d0a-2b6c4e8f1a7d", "").wantError(t, http.StatusNotFound, "NOT_FOUND")
	e.do(http.MethodGet, "/v1/intents/not-a-uuid", "").wantError(t, http.StatusBadRequest, "INVALID_REQUEST", "id")

	d := e.do(http.MethodGet, "/v1/intent-definitions/s3-bucket/versions/2", "").want(t, http.StatusOK)
	if d.str("status") != "active" || len(d.str("content_hash")) != 64 || !strings.Contains(d.raw, `"x-secret":true`) {
		t.Errorf("definition: %s", d.raw)
	}
	e.do(http.MethodGet, "/v1/intent-definitions/s3-bucket/versions/9", "").wantError(t, http.StatusNotFound, "NOT_FOUND")
	e.do(http.MethodGet, "/v1/intent-definitions/s3-bucket/versions/two", "").wantError(t, http.StatusBadRequest, "INVALID_REQUEST", "version")
	e.do(http.MethodGet, "/v1/intent-definitions/S3_Bucket/versions/2", "").wantError(t, http.StatusBadRequest, "INVALID_REQUEST", "name")
}

// 25 identical POSTs at once create one intent.
func TestConcurrent(t *testing.T) {
	e := start(t)
	const n = 25
	var wg sync.WaitGroup
	results := make([]response, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i] = e.post(ledger)
		}(i)
	}
	close(start)
	wg.Wait()
	created, ids := 0, map[string]bool{}
	for _, r := range results {
		switch r.status {
		case http.StatusAccepted:
			created++
		case http.StatusOK:
		default:
			t.Fatalf("status %d: %s", r.status, r.raw)
		}
		ids[r.str("id")] = true
	}
	if created != 1 || len(ids) != 1 {
		t.Fatalf("%d created, %d distinct ids; want 1 and 1", created, len(ids))
	}
	out, err := exec.Command("psql", e.dbURL, "-tAc", "select count(*) from trellis.intents").Output()
	if err == nil && strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("rows in trellis.intents: %s", out)
	}
}

// A published version can't change. trellis-template load refuses
// it, and so does the database. Status only moves forward.
func TestPublishedVersionsNeverChange(t *testing.T) {
	e := start(t)
	if code, out := e.template("load", filepath.Join(repoRoot, "test/intents/s3-bucket.yaml")); code != 0 || !strings.Contains(out, "unchanged") {
		t.Errorf("reloading the same file: exit %d\n%s", code, out)
	}
	edited := writeTemplate(t, "minimum: 1, title: Days", "minimum: 2, title: Days")
	if code, out := e.template("load", edited); code != 1 || !strings.Contains(out, "can't change") {
		t.Errorf("an edited published version: exit %d\n%s", code, out)
	}
	back := writeTemplate(t, "status: deprecated", "status: active")
	if code, out := e.template("load", back); code != 1 || !strings.Contains(out, "only move forward") {
		t.Errorf("deprecated -> active: exit %d\n%s", code, out)
	}
	removed := writeTemplate(t, "status: deprecated", "status: retired")
	if code, out := e.template("load", removed); code != 0 || !strings.Contains(out, "status changed (retired)") {
		t.Errorf("deprecated -> retired: exit %d\n%s", code, out)
	}
	// The database refuses it on its own, whoever writes.
	out, err := exec.Command("psql", e.dbURL, "-v", "ON_ERROR_STOP=1", "-c",
		`update trellis.intent_definitions set contract = '{"vars":{},"outputs":{}}' where name = 's3-bucket' and version = 2`).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "cannot change") {
		t.Errorf("direct UPDATE of a published contract: %v\n%s", err, out)
	}
}

// Trellis-template load refuses a broken template, naming every problem.
func TestBrokenTemplate(t *testing.T) {
	e := start(t)
	code, out := e.template("load", filepath.Join(repoRoot, "test/e2e/testdata/broken.yaml"))
	if code != 1 {
		t.Fatalf("exit %d, want 1\n%s", code, out)
	}
	for _, want := range []string{
		`unknown var "nope"`, `unknown namespace or resource "env"`, `unknown role "consumer"`,
		`dependency cycle`, `default doesn't satisfy`, `unknown namespace or resource "missing"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not name %q:\n%s", want, out)
		}
	}
	// Nothing of it reached the catalog.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	q, err := exec.CommandContext(ctx, "psql", e.dbURL, "-tAc", "select count(*) from trellis.intent_definitions where name = 'broken'").Output()
	if err == nil && strings.TrimSpace(string(q)) != "0" {
		t.Errorf("broken template rows: %s", q)
	}
}
