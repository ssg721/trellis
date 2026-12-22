// Package azuretest is a stand-in for Azure Resource Manager, for tests. It
// is strict: a call real ARM would refuse is refused here too. It keeps what
// is deployed in memory, and runs templates as ARM does.
package azuretest

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Subscription is the one the credentials can see. Group exists in it.
const (
	Subscription = "11111111-1111-1111-1111-111111111111"
	Group        = "payments"
)

// types are the resource types it knows, by whether they can hold tags.
var types = map[string]bool{
	"Microsoft.Storage/storageAccounts":                         true,
	"Microsoft.Storage/storageAccounts/blobServices/containers": false,
	"Microsoft.Network/virtualNetworks":                         true,
	"Microsoft.Network/virtualNetworks/subnets":                 false,
	"Microsoft.Authorization/locks":                             false,
	"Microsoft.Resources/resourceGroups":                        true,
}

// Cloud is the stand-in. Use it as an http.Handler.
type Cloud struct {
	// Takes is how long a deployment or a delete goes on.
	Takes time.Duration

	mu          sync.Mutex
	resources   map[string]map[string]any // by id, in lower case
	deployments map[string]*work
	deletes     map[string]*work
	operations  []string
	bodies      []string
	fail        []fault
	refuse      map[string]fault
	lose        map[string]bool
	signedOut   bool
}

// work is something ARM goes on with after it has answered.
type work struct {
	ends   time.Time
	finish func() *fault // runs once, when the time is up
	ended  bool
	fault  *fault
}

type fault struct {
	status int
	code   string
	inner  string
}

// New returns a cloud with one empty resource group.
func New() *Cloud {
	c := &Cloud{resources: map[string]map[string]any{}, deployments: map[string]*work{}, deletes: map[string]*work{},
		refuse: map[string]fault{}, lose: map[string]bool{}}
	c.Put(GroupID(Group), map[string]any{"location": "eastus"})
	return c
}

// Env is what makes the Azure provider use the stand-in at url.
func Env(url string) map[string]string {
	return map[string]string{
		"TRELLIS_AZURE_ENDPOINT":  url,
		"AZURE_TOKEN_CREDENTIALS": "ManagedIdentityCredential",
		"IDENTITY_ENDPOINT":       url + "/token",
		"IDENTITY_HEADER":         "stand-in",
	}
}

// GroupID is the id of a resource group.
func GroupID(name string) string {
	return "/subscriptions/" + Subscription + "/resourceGroups/" + name
}

// Put adds a resource that somebody else made.
func (c *Cloud) Put(id string, resource map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	resource["id"] = id
	c.resources[strings.ToLower(id)] = resource
}

// Get returns a copy of a resource, or nil.
func (c *Cloud) Get(id string) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settle()
	return maps.Clone(c.resources[strings.ToLower(id)])
}

// Remove deletes a resource by hand.
func (c *Cloud) Remove(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.resources, strings.ToLower(id))
}

// Operations lists every deployment and delete that was started.
func (c *Cloud) Operations() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.operations)
}

// Templates lists every template that was sent, without its parameters.
func (c *Cloud) Templates() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.bodies)
}

// FailNext makes the next deployment or delete that ends, fail with code.
func (c *Cloud) FailNext(code string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fail = append(c.fail, fault{inner: code})
}

// RefuseNext answers the next call with this method with an error.
func (c *Cloud) RefuseNext(method string, status int, code string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refuse[method] = fault{status: status, code: code}
}

// LoseNext does the next call with this method, but loses the answer.
func (c *Cloud) LoseNext(method string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lose[method] = true
}

// SignOut makes signing in fail from now on.
func (c *Cloud) SignOut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.signedOut = true
}

func (c *Cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settle()
	if r.URL.Path == "/token" {
		c.token(w)
		return
	}
	if r.Header.Get("Authorization") != "Bearer stand-in" {
		status, body := fault{status: 401, code: "InvalidAuthenticationToken"}.body()
		answer(w, status, body)
		return
	}
	if f, ok := c.refuse[r.Method]; ok {
		delete(c.refuse, r.Method)
		status, body := f.body()
		answer(w, status, body)
		return
	}
	status, body := c.call(w, r)
	if c.lose[r.Method] {
		delete(c.lose, r.Method)
		panic(http.ErrAbortHandler)
	}
	answer(w, status, body)
}

func (c *Cloud) token(w http.ResponseWriter) {
	if c.signedOut {
		answer(w, 400, map[string]any{"error": "invalid_client"})
		return
	}
	answer(w, 200, map[string]any{"access_token": "stand-in", "token_type": "Bearer", "resource": "arm",
		"expires_on": fmt.Sprint(time.Now().Add(time.Hour).Unix())})
}

var (
	versionRE    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}(-preview)?$`)
	deploymentRE = regexp.MustCompile(`(?i)^(/subscriptions/[^/]+(?:/resourceGroups/[^/]+)?)/providers/Microsoft\.Resources/deployments/([\w.-]{1,64})$`)
	namespaceRE  = regexp.MustCompile(`^/subscriptions/[^/]+/providers/([^/]+)$`)
	groupRE      = regexp.MustCompile(`(?i)^/subscriptions/[^/]+/resourceGroups/[^/]+`)
)

func (c *Cloud) call(w http.ResponseWriter, r *http.Request) (int, any) {
	id := r.URL.Path
	if op, ok := strings.CutPrefix(id, "/operations/"); ok {
		return c.operation(op)
	}
	if !versionRE.MatchString(r.URL.Query().Get("api-version")) {
		return fault{status: 400, code: "InvalidApiVersionParameter"}.body()
	}
	if !strings.HasPrefix(id+"/", "/subscriptions/"+Subscription+"/") {
		return fault{status: 404, code: "SubscriptionNotFound"}.body()
	}
	if m := namespaceRE.FindStringSubmatch(id); m != nil {
		return namespace(m[1])
	}
	if group := groupRE.FindString(id); group != "" && c.resources[strings.ToLower(group)] == nil {
		return fault{status: 404, code: "ResourceGroupNotFound"}.body()
	}
	if m := deploymentRE.FindStringSubmatch(id); m != nil {
		return c.deployment(r, m[1])
	}
	if group, ok := strings.CutSuffix(id, "/resources"); ok && groupRE.FindString(id) == group {
		return 200, map[string]any{"value": c.inside(group)}
	}
	return c.resource(w, r)
}

func namespace(name string) (int, any) {
	list := []any{}
	for typ, taggable := range types {
		if rest, ok := strings.CutPrefix(typ, name+"/"); ok {
			capabilities := "None"
			if taggable {
				capabilities = "CrossResourceGroupResourceMove, SupportsTags, SupportsLocation"
			}
			list = append(list, map[string]any{"resourceType": rest, "capabilities": capabilities})
		}
	}
	if len(list) == 0 {
		return fault{status: 404, code: "InvalidResourceNamespace"}.body()
	}
	return 200, map[string]any{"namespace": name, "resourceTypes": list}
}

func (c *Cloud) inside(group string) []any {
	out := []any{}
	for id, res := range c.resources {
		if strings.HasPrefix(id, strings.ToLower(group)+"/") {
			out = append(out, res)
		}
	}
	return out
}

func (c *Cloud) resource(w http.ResponseWriter, r *http.Request) (int, any) {
	key := strings.ToLower(r.URL.Path)
	now := c.resources[key]
	switch r.Method {
	case http.MethodGet:
		if now == nil {
			return fault{status: 404, code: "ResourceNotFound"}.body()
		}
		return 200, now
	case http.MethodDelete:
		if now == nil {
			return 204, nil
		}
		c.operations = append(c.operations, "DELETE "+r.URL.Path)
		op := fmt.Sprint(len(c.operations))
		c.deletes[op] = c.start(func() *fault {
			for id := range c.resources { // with everything in it
				if strings.HasPrefix(id+"/", key+"/") {
					delete(c.resources, id)
				}
			}
			return nil
		})
		c.settle()
		w.Header().Set("Azure-AsyncOperation", "http://"+r.Host+"/operations/"+op)
		return 202, nil
	}
	return fault{status: 405, code: "HttpMethodNotAllowed"}.body()
}

func (c *Cloud) operation(op string) (int, any) {
	return 200, state(c.deletes[op])
}

func (c *Cloud) deployment(r *http.Request, scope string) (int, any) {
	key := strings.ToLower(r.URL.Path)
	have := c.deployments[key]
	if r.Method == http.MethodGet {
		if have == nil {
			return fault{status: 404, code: "DeploymentNotFound"}.body()
		}
		s := state(have)
		return 200, map[string]any{"properties": map[string]any{"provisioningState": s["status"], "error": s["error"]}}
	}
	if have != nil && !have.ended {
		return fault{status: 409, code: "DeploymentActive"}.body()
	}
	var body struct {
		Location   string
		Properties struct {
			Mode       string
			Template   template
			Parameters map[string]struct{ Value any }
		}
	}
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil || body.Properties.Mode != "Incremental" {
		return fault{status: 400, code: "InvalidRequestContent"}.body()
	}
	if inGroup := groupRE.MatchString(scope); inGroup == (body.Location != "") {
		return fault{status: 400, code: "LocationRequired"}.body()
	}
	params := map[string]any{}
	for name, p := range body.Properties.Parameters {
		params[name] = p.Value
	}
	id, res, bad := body.Properties.Template.evaluate(scope, params)
	if bad != "" {
		return fault{status: 400, code: "InvalidTemplateDeployment", inner: bad}.body()
	}
	sent, _ := json.Marshal(body.Properties.Template)
	c.bodies = append(c.bodies, string(sent))
	c.operations = append(c.operations, "DEPLOY "+id)
	c.deployments[key] = c.start(func() *fault {
		c.resources[strings.ToLower(id)] = res
		return nil
	})
	return 201, map[string]any{"properties": map[string]any{"provisioningState": "Accepted"}}
}

func (c *Cloud) start(finish func() *fault) *work {
	return &work{ends: time.Now().Add(c.Takes), finish: finish}
}

// settle ends the work whose time is up.
func (c *Cloud) settle() {
	for _, all := range []map[string]*work{c.deployments, c.deletes} {
		for _, w := range all {
			if w.ended || time.Now().Before(w.ends) {
				continue
			}
			w.ended = true
			if len(c.fail) > 0 {
				w.fault, c.fail = &c.fail[0], c.fail[1:]
				continue
			}
			w.fault = w.finish()
		}
	}
}

// state is work as ARM shows it. The reason of a failure is JSON inside a
// message, as many services give it.
func state(w *work) map[string]any {
	switch {
	case w == nil:
		return map[string]any{"status": "Succeeded"} // long ago
	case !w.ended:
		return map[string]any{"status": "Running"}
	case w.fault != nil:
		reason, _ := json.Marshal(map[string]any{"error": map[string]any{"code": w.fault.inner, "message": "it failed on ledger"}})
		return map[string]any{"status": "Failed", "error": map[string]any{"code": "DeploymentFailed", "message": "see details",
			"details": []any{map[string]any{"code": "Conflict", "message": string(reason)}}}}
	}
	return map[string]any{"status": "Succeeded"}
}

func (f fault) body() (int, any) {
	e := map[string]any{"code": f.code, "message": "about ledger in " + Subscription}
	if f.inner != "" {
		e["details"] = []any{map[string]any{"code": f.inner, "message": "about ledger"}}
	}
	return f.status, map[string]any{"error": e}
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

// ID is the id of a resource in a resource group, as in
// ID(Group, "Microsoft.Storage/storageAccounts", "ledger").
func ID(group, typ, name string) string {
	return resourceID(GroupID(group), typ, name)
}

func resourceID(scope, typ, name string) string {
	kinds, names := strings.Split(typ, "/"), strings.Split(name, "/")
	if len(names) != len(kinds)-1 {
		return ""
	}
	if typ == "Microsoft.Resources/resourceGroups" {
		return scope + "/resourceGroups/" + name
	}
	id := scope + "/providers/" + kinds[0]
	for i, n := range names {
		id += "/" + kinds[i+1] + "/" + url.PathEscape(n)
	}
	return id
}
