package e2e

import (
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// serveProvider starts the fake provider as its own program and returns its URL.
func (e *env) serveProvider(extraEnv ...string) string {
	e.t.Helper()
	_, url := e.startProvider(freeAddr(e.t), extraEnv...)
	return url
}

func (e *env) startProvider(addr string, extraEnv ...string) (*proc, string) {
	e.t.Helper()
	p := e.run("trellis-provider-fake", append(extraEnv, "TRELLIS_FAKE_DB_URL="+e.dbURL, "TRELLIS_PROVIDER_ADDR="+addr)...)
	eventually(e.t, "the provider to serve", 10*time.Second, func() bool {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	return p, "http://" + addr
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// A provider can run as its own program. While it is down, work waits and
// the intent says so; when it is back, the work finishes.
func TestProviderAsItsOwnProgram(t *testing.T) {
	e := start(t)
	addr := freeAddr(t)
	e.run("trellis-reconciler", "TRELLIS_PROVIDERS=aws=http://"+addr)

	id := e.post(ledger).want(t, http.StatusAccepted).str("id")
	var errs string
	eventually(t, "the intent to show that its provider is down", 10*time.Second, func() bool {
		r := e.do(http.MethodGet, "/v1/intents/"+id, "")
		errs = e.sql(`select errors from trellis.intents`)
		return r.str("status") == "provisioning" && strings.Contains(errs, "PROVIDER_UNREACHABLE")
	})
	if strings.Contains(errs, "127.0.0.1") {
		t.Errorf("errors must not show addresses: %s", errs)
	}

	p, _ := e.startProvider(addr)
	e.waitReady(id)
	p.kill()
	if got := e.sql(`select count(*) from fake_cloud.resources`); got != "1" {
		t.Errorf("resources: %s, want 1", got)
	}
}

// Work that takes a while is asked about again with the same token, not held
// open or counted as a failure, and what depends on it waits.
func TestSlowCreate(t *testing.T) {
	e, _ := startBuckets(t)
	e.extra = append(e.extra, "TRELLIS_FAKE_CREATE_TAKES=2s")
	e.run("trellis-reconciler")
	id := e.post(ledgerBuckets).want(t, http.StatusAccepted).str("id")

	eventually(t, "the log bucket to be started", 10*time.Second, func() bool {
		return e.sql(`select count(*) from fake_cloud.resources`) == "1"
	})
	time.Sleep(300 * time.Millisecond)
	if got := e.sql(`select string_agg(distinct phase || ':' || attempts || ':' || (last_error is null), ',') from trellis.node_status`); got != "pending:0:true" {
		t.Errorf("in progress is no failure: %s", got)
	}
	if got := e.sql(`select count(*) from fake_cloud.resources`); got != "1" {
		t.Errorf("dependents must wait for the log bucket: %s resources", got)
	}
	eventually(t, "the intent to be ready", 40*time.Second, func() bool {
		return e.do(http.MethodGet, "/v1/intents/"+id, "").str("status") == "ready"
	})
	if got := e.sql(`select count(*), bool_and(create_token = last_token) from fake_cloud.resources`); got != "3|t" {
		t.Errorf("one resource each, asked about with the same token: %s", got)
	}
}
