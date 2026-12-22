package e2e

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ssg721/trellis/provider/azure/azuretest"
)

// startAzure runs Trellis with the Azure example and the Azure provider as
// its own program, against a stand-in for Azure.
func startAzure(t *testing.T) (*env, *azuretest.Cloud) {
	t.Helper()
	e := newEnv(t, filepath.Join(repoRoot, "examples/azure/storage-account.yaml")).serve()
	cloud := azuretest.New()
	srv := httptest.NewServer(cloud)
	t.Cleanup(srv.Close)
	addr := freeAddr(t)
	settings := []string{"TRELLIS_PROVIDER_ADDR=" + addr}
	for k, v := range azuretest.Env(srv.URL) {
		settings = append(settings, k+"="+v)
	}
	e.run("trellis-provider-azure", settings...)
	e.extra = append(e.extra, "TRELLIS_PROVIDERS=azure=http://"+addr, "TRELLIS_REFRESH_INTERVAL=1s")
	return e, cloud
}

const invoices = `{"definition":"storage-account","team":"payments","name":"invoices","vars":{
	"subscription":"` + azuretest.Subscription + `","resource_group":"` + azuretest.Group + `","location":"eastus",
	"account_name":"ledger","container_name":"invoices"}}`

// An intent through the Azure provider: created in order, changed, put back
// after somebody changed it by hand, and deleted.
func TestAzureJourney(t *testing.T) {
	e, cloud := startAzure(t)
	e.run("trellis-reconciler")
	account := azuretest.ID(azuretest.Group, "Microsoft.Storage/storageAccounts", "ledger")
	container := azuretest.ID(azuretest.Group, "Microsoft.Storage/storageAccounts/blobServices/containers", "ledger/default/invoices")
	redundancy := func() any {
		sku, _ := cloud.Get(account)["sku"].(map[string]any)
		return sku["name"]
	}

	id := e.post(invoices).want(t, http.StatusAccepted).str("id")
	r := e.waitReady(id)
	out := r.body["outputs"].(map[string]any)
	if out["account_id"] != account || out["container_id"] != container || !strings.Contains(r.raw, "https://ledger.blob.core.windows.net/") {
		t.Errorf("outputs: %v", out)
	}
	if got := strings.Join(cloud.Operations(), ", "); got != "DEPLOY "+account+", DEPLOY "+container {
		t.Errorf("want the account, then its container: %s", got)
	}

	changed := strings.Replace(invoices, `"account_name"`, `"redundancy":"Standard_GRS","account_name"`, 1)
	e.doWith(http.MethodPut, "/v1/intents/"+id, `"1"`, changed).want(t, http.StatusAccepted)
	e.waitGeneration(id, 2)
	if redundancy() != "Standard_GRS" {
		t.Errorf("redundancy: %v", redundancy())
	}

	byHand := cloud.Get(account)
	byHand["sku"] = map[string]any{"name": "Standard_LRS"}
	cloud.Put(account, byHand)
	eventually(t, "the change by hand to be put back", 30*time.Second, func() bool { return redundancy() == "Standard_GRS" })
	e.waitReady(id)

	e.doWith(http.MethodDelete, "/v1/intents/"+id, `"2"`, "").want(t, http.StatusAccepted)
	eventually(t, "the intent to be gone", 30*time.Second, func() bool {
		return e.do(http.MethodGet, "/v1/intents/"+id, "").status == http.StatusNotFound
	})
	if cloud.Get(account) != nil || cloud.Get(container) != nil {
		t.Error("something is left in Azure")
	}
}

// A reconciler that crashes while Azure works doesn't deploy again.
func TestAzureCrashWhileDeploying(t *testing.T) {
	e, cloud := startAzure(t)
	cloud.Takes = 2 * time.Second
	rec := e.run("trellis-reconciler")
	id := e.post(invoices).want(t, http.StatusAccepted).str("id")
	eventually(t, "the deployment to start", 10*time.Second, func() bool { return len(cloud.Operations()) == 1 })
	rec.kill()
	e.run("trellis-reconciler")
	eventually(t, "the intent to be ready", 60*time.Second, func() bool {
		return e.do(http.MethodGet, "/v1/intents/"+id, "").str("status") == "ready"
	})
	if got := cloud.Operations(); len(got) != 2 {
		t.Errorf("want one deployment for each resource, got %v", got)
	}
}
