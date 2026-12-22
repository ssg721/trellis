package azure_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/azure"
	"github.com/ssg721/trellis/provider/azure/azuretest"
	"github.com/ssg721/trellis/provider/providertest"
)

const (
	account   = "Microsoft.Storage/storageAccounts"
	container = "Microsoft.Storage/storageAccounts/blobServices/containers"
	network   = "Microsoft.Network/virtualNetworks"
	lock      = "Microsoft.Authorization/locks"
	group     = "Microsoft.Resources/resourceGroups"
	version   = "@2023-05-01"
)

var target = map[string]any{"subscription": azuretest.Subscription, "resource_group": azuretest.Group, "location": "eastus"}

type harness struct {
	*testing.T
	cloud *azuretest.Cloud
	p     provider.Provider
	log   *bytes.Buffer
}

func start(t *testing.T) harness {
	t.Helper()
	cloud, log := azuretest.New(), &bytes.Buffer{}
	srv := httptest.NewUnstartedServer(cloud)
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	srv.Start()
	t.Cleanup(srv.Close)
	for k, v := range azuretest.Env(srv.URL) {
		t.Setenv(k, v)
	}
	p, err := azure.New(azure.Options{Endpoint: srv.URL}, slog.New(slog.NewTextHandler(log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return harness{t, cloud, p, log}
}

func create(typ string, props map[string]any) provider.Request {
	return provider.Request{NodeID: uuid.New(), DesiredVersion: 1, Operation: provider.OpCreate, Token: uuid.NewString(),
		Type: typ + version, Target: target, Properties: props}
}

// next follows req with another operation and other properties.
func next(req provider.Request, operation, id string, props map[string]any) provider.Request {
	out := req
	out.Operation, out.Token, out.ExternalID = operation, uuid.NewString(), id
	out.Previous = provider.Settings{Properties: req.Properties, Tags: req.Tags}
	out.Properties = props
	return out
}

func storage(name string, properties map[string]any) map[string]any {
	return map[string]any{"name": name, "location": "eastus", "sku": map[string]any{"name": "Standard_LRS"}, "properties": properties}
}

type call func(context.Context, provider.Request) (provider.Result, error)

// finish repeats a call, as the reconciler does, until it isn't in progress.
func finish(c call, req provider.Request) (provider.Result, error) {
	for range 200 {
		res, err := c(context.Background(), req)
		if err != nil || !res.InProgress {
			return res, err
		}
		req.Repeat = req.Operation == provider.OpCreate
		time.Sleep(10 * time.Millisecond)
	}
	return provider.Result{}, errors.New("still in progress")
}

func (h harness) apply(req provider.Request) provider.Result {
	h.Helper()
	res, err := finish(h.p.Apply, req)
	if err != nil {
		h.Fatalf("%s: %+v %v", req.Operation, res, err)
	}
	return res
}

// fails makes a call and returns its error, which must never name a resource
// or a subscription.
func (h harness) fails(c call, req provider.Request, class provider.Class, code string) (provider.Result, *provider.Error) {
	h.Helper()
	res, err := finish(c, req)
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Class != class || pe.Code != code {
		h.Fatalf("want %s %s, got %+v %v", class, code, res, err)
	}
	if strings.Contains(pe.Message, "ledger") || strings.Contains(pe.Message, azuretest.Subscription) {
		h.Errorf("users would see a name: %s", pe.Message)
	}
	return res, pe
}

func (h harness) operations(want ...string) {
	h.Helper()
	if got := h.cloud.Operations(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		h.Errorf("asked of Azure:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func id(typ, name string) string { return azuretest.ID(azuretest.Group, typ, name) }

func TestContract(t *testing.T) {
	for name, takes := range map[string]time.Duration{"quick": 0, "slow": 250 * time.Millisecond} {
		for typ, resource := range map[string]string{account: "ledger", container: "ledger/default/invoices", group: azuretest.Group + "2"} {
			t.Run(name+" "+typ, func(t *testing.T) {
				h := start(t)
				h.cloud.Takes = takes
				at := map[string]any{"subscription": azuretest.Subscription, "resource_group": azuretest.Group, "location": "eastus"}
				if typ == group {
					at["resource_group"] = resource
				}
				providertest.Contract(t, h.p, typ+version, at, func(version int) map[string]any {
					return map[string]any{"name": resource, "properties": map[string]any{"days": json.Number(string(rune('0' + version)))}}
				})
				if got := h.cloud.Operations(); len(got) != 3 {
					t.Errorf("want two deployments and one delete, got %v", got)
				}
			})
		}
	}
}

// Nothing Azure already has is ever taken over, changed or deleted.
func TestOnlyTouchesItsOwn(t *testing.T) {
	h := start(t)
	h.cloud.Put(id(account, "ledger"), map[string]any{"name": "ledger", "tags": map[string]any{"owner": "finance"}})
	h.fails(h.p.Apply, create(account, storage("ledger", nil)), provider.ActionRequired, "RESOURCE_ALREADY_EXISTS")

	// A container can't be tagged, so one that exists is never assumed to be ours.
	h.cloud.Put(id(container, "ledger/default/x"), map[string]any{"name": "x"})
	h.fails(h.p.Apply, create(container, map[string]any{"name": "ledger/default/x"}), provider.ActionRequired, "RESOURCE_ALREADY_EXISTS")
	h.operations()

	// Ours, until somebody replaces it.
	req := create(account, storage("ours", nil))
	made := h.apply(req).ExternalID
	h.cloud.Put(made, map[string]any{"name": "ours", "tags": map[string]any{"trellis-node-id": uuid.NewString()}})
	h.fails(h.p.Apply, next(req, provider.OpUpdate, made, storage("ours", nil)), provider.ActionRequired, "RESOURCE_NOT_OURS")
	h.fails(h.p.Read, next(req, provider.OpRead, made, nil), provider.ActionRequired, "RESOURCE_NOT_OURS")
	h.fails(h.p.Delete, next(req, provider.OpDelete, made, nil), provider.ActionRequired, "RESOURCE_NOT_OURS")
	h.operations("DEPLOY " + made)
}

// Azure deletes a resource group with everything in it, so one that isn't
// empty stays.
func TestGroupWithSomethingInIt(t *testing.T) {
	h := start(t)
	req := create(group, map[string]any{"name": "team", "location": "eastus"})
	req.Target = map[string]any{"subscription": azuretest.Subscription, "resource_group": "team", "location": "eastus"}
	made := h.apply(req).ExternalID
	theirs := azuretest.ID("team", network, "theirs")
	h.cloud.Put(theirs, map[string]any{"name": "theirs"})
	h.fails(h.p.Delete, next(req, provider.OpDelete, made, nil), provider.Transient, "AZURE_GROUP_NOT_EMPTY")
	if h.cloud.Get(theirs) == nil {
		t.Fatal("somebody else's network was deleted")
	}
	h.cloud.Remove(theirs)
	if _, err := finish(h.p.Delete, next(req, provider.OpDelete, made, nil)); err != nil || h.cloud.Get(made) != nil {
		t.Errorf("an empty group should go: %v", err)
	}
}

// A deployment replaces a resource's tags. Those of other people stay.
func TestTagsAndOutputs(t *testing.T) {
	h := start(t)
	req := create(account, storage("ledger", map[string]any{"tls": "1.2"}))
	req.Tags = map[string]any{"team": "payments", "old": "x"}
	res := h.apply(req)
	if res.ExternalID != id(account, "ledger") || res.Outputs["id"] != res.ExternalID || res.Outputs["tls"] != "1.2" || res.Outputs["primaryEndpoints"] == nil {
		t.Errorf("outputs: %v", res.Outputs)
	}
	if inner := res.Outputs["properties"].(map[string]any); inner["tls"] != "1.2" || inner["provisioningState"] != nil {
		t.Errorf("properties: %v", inner)
	}

	now := h.cloud.Get(res.ExternalID)
	now["tags"].(map[string]any)["cost"] = "42"
	now["tags"].(map[string]any)["TEAM"] = "payments" // Azure ignores the case, and may change it
	delete(now["tags"].(map[string]any), "team")
	h.cloud.Put(res.ExternalID, now)
	update := next(req, provider.OpUpdate, res.ExternalID, req.Properties)
	update.Tags = map[string]any{"team": "risk"}
	h.apply(update)
	got, _ := json.Marshal(h.cloud.Get(res.ExternalID)["tags"])
	if want := `{"cost":"42","team":"risk","trellis-node-id":"` + req.NodeID.String() + `"}`; string(got) != want {
		t.Errorf("tags: %s, want %s", got, want)
	}

	h.fails(h.p.Apply, next(update, provider.OpUpdate, res.ExternalID, storage("renamed", nil)), provider.Invalid, "REPLACE_NOT_SUPPORTED")
}

// What users send is never run as a template expression, and never kept in
// the template, where everybody who can see deployments could read it.
func TestValuesStayOutOfTheTemplate(t *testing.T) {
	h := start(t)
	const evil = "[listKeys(resourceId('Microsoft.Storage/storageAccounts','theirs'),'2023-05-01').keys[0].value]"
	res := h.apply(create(account, storage("ledger", map[string]any{"note": evil, "password": "hunter2"})))
	if res.Outputs["note"] != evil {
		t.Errorf("the text changed: %v", res.Outputs["note"])
	}
	sent := strings.Join(h.cloud.Templates(), "")
	if strings.Contains(sent, "listKeys") || strings.Contains(sent, "hunter2") || !strings.Contains(sent, "secureObject") {
		t.Errorf("template: %s", sent)
	}
}

// Everything must be inside the target: teams can be limited to some.
func TestStaysInsideTheTarget(t *testing.T) {
	h := start(t)
	locked := func(on string) provider.Request {
		return create(lock, map[string]any{"scope": on, "name": "keep", "properties": map[string]any{"level": "CanNotDelete"}})
	}
	h.apply(create(account, storage("ledger", nil)))
	res := h.apply(locked(id(account, "ledger")))
	if res.ExternalID != id(account, "ledger")+"/providers/Microsoft.Authorization/locks/keep" {
		t.Errorf("lock: %s", res.ExternalID)
	}
	for _, on := range []string{
		azuretest.GroupID("payments2"),
		"/subscriptions/22222222-2222-2222-2222-222222222222",
		azuretest.GroupID(azuretest.Group) + "/../other",
		azuretest.GroupID(azuretest.Group) + "?x=",
	} {
		h.fails(h.p.Apply, locked(on), provider.Invalid, "AZURE_OUTSIDE_TARGET")
	}
	h.fails(h.p.Apply, create(group, map[string]any{"name": "other", "location": "eastus"}), provider.Invalid, "AZURE_OUTSIDE_TARGET")

	for _, props := range []map[string]any{
		nil, storage("a/b", nil), storage("..", nil), storage("x?y", nil),
		{"name": "x", "dependsOn": []any{"y"}}, {"name": "x", "a').b": 1},
	} {
		h.fails(h.p.Apply, create(account, props), provider.Invalid, "AZURE_RESOURCE_INVALID")
	}
	bad := create(account, storage("x", nil))
	bad.Type = account // no API version
	h.fails(h.p.Apply, bad, provider.Invalid, "AZURE_RESOURCE_INVALID")
	bad = create(account, storage("x", nil))
	bad.Target = map[string]any{"resource_group": "payments"}
	h.fails(h.p.Apply, bad, provider.Invalid, "AZURE_TARGET_INCOMPLETE")
}

// A create whose answer is lost is found again by its token.
func TestLostAnswer(t *testing.T) {
	h := start(t)
	h.cloud.Takes = 100 * time.Millisecond
	req := create(account, storage("ledger", nil))
	h.cloud.LoseNext(http.MethodPut)
	if _, pe := h.fails(h.p.Apply, req, provider.Transient, "AZURE_UNREACHABLE"); !pe.Unsettled {
		t.Error("a lost answer must be unsettled")
	}
	req.Repeat = true

	// While it is open, an error that says nothing about it keeps it open ...
	h.cloud.RefuseNext(http.MethodGet, http.StatusForbidden, "AuthorizationFailed")
	if _, pe := h.fails(h.p.Apply, req, provider.ActionRequired, "AZURE_ACCESS_DENIED"); !pe.Unsettled {
		t.Error("an earlier create may still work out")
	}
	// ... until it is found.
	h.apply(req)
	h.operations("DEPLOY " + id(account, "ledger"))
}

// After a restart, the provider doesn't know which deletes it started.
func TestDeleteAfterRestart(t *testing.T) {
	h := start(t)
	req := create(account, storage("ledger", nil))
	made := h.apply(req).ExternalID
	h.cloud.Takes = 100 * time.Millisecond
	del := next(req, provider.OpDelete, made, nil)
	if res, err := h.p.Delete(context.Background(), del); err != nil || !res.InProgress {
		t.Fatalf("%+v %v", res, err)
	}
	other, err := azure.New(azure.Options{Endpoint: os.Getenv("TRELLIS_AZURE_ENDPOINT")}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := finish(other.Delete, del); err != nil || h.cloud.Get(made) != nil {
		t.Errorf("delete: %v", err)
	}
}

func TestFailures(t *testing.T) {
	h := start(t)
	for code, want := range map[string]struct {
		class provider.Class
		code  string
	}{
		"AuthorizationFailed":        {provider.ActionRequired, "AZURE_ACCESS_DENIED"},
		"RequestDisallowedByPolicy":  {provider.ActionRequired, "AZURE_POLICY"},
		"SkuNotAvailable":            {provider.ActionRequired, "AZURE_NO_CAPACITY"},
		"StorageAccountAlreadyTaken": {provider.ActionRequired, "RESOURCE_ALREADY_EXISTS"},
		"PropertyChangeNotAllowed":   {provider.Invalid, "REPLACE_NOT_SUPPORTED"},
		"InternalServerError":        {provider.Transient, "AZURE_PROBLEM"},
		"SomethingNew":               {provider.ActionRequired, "AZURE_ERROR"},
	} {
		h.cloud.FailNext(code)
		req := create(account, storage("ledger"+strings.ToLower(code), nil))
		if res, pe := h.fails(h.p.Apply, req, want.class, want.code); pe.Unsettled || res.ExternalID != "" {
			t.Errorf("%s: Azure said for certain that nothing was made: %+v %+v", code, res, pe)
		}
		if !strings.Contains(h.log.String(), code) {
			t.Errorf("%s: Azure's own words must be in the log", code)
		}
		req.Token = uuid.NewString() // as Trellis does after a certain answer
		h.apply(req)
	}

	// An update that failed keeps the resource, and a delete that failed isn't done.
	req := create(account, storage("ledger", nil))
	made := h.apply(req).ExternalID
	h.cloud.FailNext("QuotaExceeded")
	if res, _ := h.fails(h.p.Apply, next(req, provider.OpUpdate, made, req.Properties), provider.ActionRequired, "AZURE_QUOTA"); res.ExternalID != made {
		t.Errorf("the resource it left behind is lost: %+v", res)
	}
	h.cloud.FailNext("ScopeLocked")
	h.fails(h.p.Delete, next(req, provider.OpDelete, made, nil), provider.ActionRequired, "AZURE_LOCKED")

	h.fails(h.p.Apply, create("Microsoft.No/such", map[string]any{"name": "x"}), provider.Invalid, "AZURE_TYPE_NOT_FOUND")
	lost := create(account, storage("ledger", nil))
	lost.Target = map[string]any{"subscription": azuretest.Subscription, "resource_group": "nowhere"}
	h.fails(h.p.Apply, lost, provider.ActionRequired, "AZURE_GROUP_NOT_FOUND")
	h.cloud.RefuseNext(http.MethodGet, http.StatusTooManyRequests, "")
	h.fails(h.p.Apply, create(account, storage("ledger9", nil)), provider.Transient, "AZURE_THROTTLED")
}

// A subscription the credentials can't see must not look like one where the
// resource is gone: Trellis would forget it.
func TestNoAccessIsNotGone(t *testing.T) {
	h := start(t)
	req := create(account, storage("ledger", nil))
	made := h.apply(req).ExternalID
	for what, c := range map[string]call{"read": h.p.Read, "delete": h.p.Delete} {
		h.cloud.RefuseNext(http.MethodGet, http.StatusNotFound, "SubscriptionNotFound")
		if _, pe := h.fails(c, next(req, what, made, nil), provider.ActionRequired, "AZURE_SUBSCRIPTION_NOT_FOUND"); pe.Unsettled {
			t.Errorf("%s: nothing was started", what)
		}
	}
	h.operations("DEPLOY " + made)

	h = start(t)
	h.cloud.SignOut()
	if _, pe := h.fails(h.p.Apply, create(account, storage("ledger", nil)), provider.ActionRequired, "AZURE_CREDENTIALS"); pe.Unsettled {
		t.Error("nothing was started, so the intent can be deleted")
	}
}

func TestLookup(t *testing.T) {
	h := start(t)
	h.cloud.Put(azuretest.GroupID("shared"), map[string]any{"name": "shared"})
	h.cloud.Put(azuretest.ID("shared", network, "hub"), map[string]any{"name": "hub", "properties": map[string]any{"space": "10.0.0.0/8"}})
	look := func(typ string, props map[string]any) provider.Request {
		req := create(typ, props)
		req.Operation = provider.OpLookup
		return req
	}
	res, err := h.p.Lookup(context.Background(), look(network, map[string]any{"name": "hub", "resourceGroup": "shared"}))
	if err != nil || res.ExternalID != azuretest.ID("shared", network, "hub") || res.Outputs["space"] != "10.0.0.0/8" {
		t.Errorf("%+v %v", res, err)
	}
	if res, err = h.p.Lookup(context.Background(), look(group, map[string]any{"name": "shared"})); err != nil || res.ExternalID != azuretest.GroupID("shared") {
		t.Errorf("%+v %v", res, err)
	}
	h.fails(h.p.Lookup, look(network, map[string]any{"name": "hub"}), provider.ActionRequired, "AZURE_NOTHING_FOUND")
	h.fails(h.p.Lookup, look(network, map[string]any{"nmae": "hub"}), provider.Invalid, "LOOKUP_INVALID")
	h.fails(h.p.Lookup, look(network, map[string]any{"name": "../x"}), provider.Invalid, "LOOKUP_INVALID")
	h.operations()
}
