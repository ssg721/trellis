// Package awstest is a stand-in for AWS, for tests: the few calls the
// provider makes to Cloud Control, CloudFormation, EC2, Route 53 and STS, over the real
// protocols. It is strict where AWS is: operations take time, a client token
// always gives the same operation, one operation runs on a resource at a
// time, bucket names are global, and create-only properties can't change.
//
// It isn't AWS. It shows that the provider follows the documented API, not
// that AWS accepts a given setting.
package awstest

import (
	"embed"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

//go:embed schemas
var schemas embed.FS

// Cloud is the stand-in. Serve it, and point AWS_ENDPOINT_URL at it. An
// access key ending in 12 digits belongs to that account.
type Cloud struct {
	// Takes is how long each operation stays in progress.
	Takes time.Duration

	mu        sync.Mutex
	resources map[string]*Resource  // by type and id
	byToken   map[string]*operation // by client token
	ops       []*operation
	failNext  map[string][]string // operation -> codes of its next failures
	refuse    map[string][]string // call -> exceptions of its next answers
	drop      map[string]int      // call -> answers to lose after doing the work

	zones      map[string]*zone // Route 53, by hosted zone id
	dnsChanges []dnsChange

	subnets  []Subnet // EC2
	groups   []SecurityGroup
	services map[string][]string // endpoint services, and the zones each covers
}

// Resource is one resource in the pretend AWS.
type Resource struct {
	Type, ID, Account string
	Properties        map[string]any
	InUse             bool // can't be deleted, like a bucket with objects
}

type operation struct {
	token, kind, typ, id, account, body string
	ready                               time.Time
	settled                             bool
	code                                string // why it failed
}

// New returns an empty stand-in.
func New() *Cloud {
	return &Cloud{resources: map[string]*Resource{}, byToken: map[string]*operation{},
		failNext: map[string][]string{}, refuse: map[string][]string{}, drop: map[string]int{}, zones: map[string]*zone{}, services: map[string][]string{}}
}

// FailNext makes the next operation of this kind (CREATE, UPDATE, DELETE)
// run and then fail with code.
func (c *Cloud) FailNext(kind, code string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failNext[kind] = append(c.failNext[kind], code)
}

// RefuseNext makes the next call (such as CreateResource) fail with an
// exception, before anything starts.
func (c *Cloud) RefuseNext(call, exception string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refuse[call] = append(c.refuse[call], exception)
}

// LoseNext does what the next such call asks, and loses the answer.
func (c *Cloud) LoseNext(call string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drop[call] += 3 // the SDK tries a call three times
}

// Put adds a resource somebody else made.
func (c *Cloud) Put(r Resource) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resources[r.Type+" "+r.ID] = &r
}

// With runs fn on every resource, safely. fn may change them.
func (c *Cloud) With(fn func(map[string]*Resource)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settle()
	fn(c.resources)
}

// Operations lists every operation so far, oldest first, such as
// "CREATE AWS::S3::Bucket".
func (c *Cloud) Operations() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, op := range c.ops {
		out = append(out, op.kind+" "+op.typ)
	}
	return out
}

var accountIn = regexp.MustCompile(`Credential=[A-Za-z]*(\d{12})/`)

func (c *Cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	account := ""
	if m := accountIn.FindStringSubmatch(r.Header.Get("Authorization")); m != nil {
		account = m[1]
	}
	if target := r.Header.Get("X-Amz-Target"); target != "" {
		c.cloudControl(w, strings.TrimPrefix(target, "CloudApiService."), account, body)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/2013-04-01/") {
		c.route53(w, r, account, body)
		return
	}
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	_ = r.ParseForm()
	action := r.Form.Get("Action")
	if r.Form.Get("Version") == "2016-11-15" {
		c.ec2(w, r.Form, account)
		return
	}
	result := ""
	switch action {
	case "GetCallerIdentity":
		result = "<Account>" + account + "</Account><Arn>arn:aws:iam::" + account + ":user/test</Arn><UserId>U</UserId>"
	case "AssumeRole":
		key := "ASIA" + regexp.MustCompile(`\d{12}`).FindString(r.Form.Get("RoleArn"))
		result = "<Credentials><AccessKeyId>" + key + "</AccessKeyId><SecretAccessKey>s</SecretAccessKey><SessionToken>t</SessionToken><Expiration>" +
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + "</Expiration></Credentials>"
	case "DescribeType":
		schema, err := schemas.ReadFile("schemas/" + strings.ReplaceAll(r.Form.Get("TypeName"), "::", "-") + ".json")
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, "<ErrorResponse><Error><Type>Sender</Type><Code>TypeNotFoundException</Code><Message>no such type</Message></Error></ErrorResponse>")
			return
		}
		result = "<Schema>" + html.EscapeString(string(schema)) + "</Schema>"
	}
	fmt.Fprintf(w, "<%sResponse><%sResult>%s</%sResult></%sResponse>", action, action, result, action, action)
}

type input struct {
	TypeName, Identifier, DesiredState, PatchDocument, ClientToken, RequestToken string
}

func (c *Cloud) cloudControl(w http.ResponseWriter, call, account string, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settle()
	var in input
	_ = json.Unmarshal(body, &in)
	w.Header().Set("Content-Type", "application/x-amz-json-1.0")
	fail := func(code, message string) {
		w.Header().Set("X-Amzn-ErrorType", code)
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"__type": "com.amazonaws.cloudapiservice#" + code, "Message": message})
	}
	if q := c.refuse[call]; len(q) > 0 {
		c.refuse[call] = q[1:]
		fail(q[0], "refused in account "+account)
		return
	}

	var op *operation
	switch call {
	case "GetResource":
		res := c.resources[in.TypeName+" "+in.Identifier]
		if res == nil || res.Account != account {
			fail("ResourceNotFoundException", in.Identifier+" was not found")
			return
		}
		props, _ := json.Marshal(res.Properties)
		_ = json.NewEncoder(w).Encode(map[string]any{"TypeName": in.TypeName,
			"ResourceDescription": map[string]string{"Identifier": in.Identifier, "Properties": string(props)}})
		return
	case "GetResourceRequestStatus":
		for _, o := range c.ops {
			if o.token == in.RequestToken {
				op = o
			}
		}
	case "CreateResource", "UpdateResource", "DeleteResource":
		next := &operation{kind: strings.ToUpper(strings.TrimSuffix(call, "Resource")), typ: in.TypeName, id: in.Identifier,
			account: account, body: in.DesiredState + in.PatchDocument, ready: time.Now().Add(c.Takes)}
		if next.kind == "CREATE" {
			next.id = c.newID(in)
		}
		op = c.byToken[in.ClientToken]
		if op != nil && (op.body != next.body || op.kind != next.kind) {
			fail("ClientTokenConflictException", "the token was used for another request")
			return
		}
		if op == nil {
			for _, o := range c.ops {
				if !o.settled && o.typ == next.typ && o.id == next.id {
					fail("ConcurrentOperationException", "another operation is running on "+o.id)
					return
				}
			}
			op = next
			op.token = fmt.Sprintf("request-%d", len(c.ops)+1)
			c.byToken[in.ClientToken] = op
			c.ops = append(c.ops, op)
			c.settle()
		}
	}
	if op == nil {
		fail("RequestTokenNotFoundException", "no such request")
		return
	}
	if c.drop[call] > 0 {
		c.drop[call]--
		panic(http.ErrAbortHandler) // the connection breaks: no answer
	}
	ev := map[string]any{"TypeName": op.typ, "Identifier": op.id, "RequestToken": op.token, "Operation": op.kind, "OperationStatus": "IN_PROGRESS"}
	if op.settled {
		ev["OperationStatus"] = "SUCCESS"
		if op.code != "" {
			ev["OperationStatus"], ev["ErrorCode"], ev["StatusMessage"] = "FAILED", op.code, "failed on "+op.id+" in "+op.account
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ProgressEvent": ev})
}

func (c *Cloud) newID(in input) string {
	var state map[string]any
	_ = json.Unmarshal([]byte(in.DesiredState), &state)
	for _, k := range primary(in.TypeName) {
		if id, ok := state[k].(string); ok {
			return id
		}
	}
	if in.TypeName == "AWS::EC2::VPCEndpoint" {
		return fmt.Sprintf("vpce-%d", len(c.ops)+1)
	}
	return fmt.Sprintf("made-by-aws-%d", len(c.ops)+1)
}

func primary(typ string) []string {
	switch typ {
	case "AWS::S3::BucketPolicy":
		return []string{"Bucket"}
	case "AWS::EC2::VPCEndpoint":
		return []string{"Id"}
	}
	return []string{"BucketName"}
}

// settle finishes operations whose time has come.
func (c *Cloud) settle() {
	for _, op := range c.ops {
		if !op.settled && !time.Now().Before(op.ready) {
			op.settled = true
			op.code = c.run(op)
		}
	}
}

// run does an operation, and returns its error code.
func (c *Cloud) run(op *operation) string {
	key := op.typ + " " + op.id
	res := c.resources[key]
	if op.kind == "CREATE" && res != nil {
		return "AlreadyExists"
	}
	if op.kind != "CREATE" && (res == nil || res.Account != op.account) {
		return "NotFound"
	}
	planned := ""
	if q := c.failNext[op.kind]; len(q) > 0 {
		planned, c.failNext[op.kind] = q[0], q[1:]
		if planned != "NotStabilized" { // the one failure that leaves the resource behind
			return planned
		}
	}
	switch op.kind {
	case "CREATE":
		props := map[string]any{}
		_ = json.Unmarshal([]byte(op.body), &props)
		if op.typ == "AWS::S3::BucketPolicy" && c.resources["AWS::S3::Bucket "+op.id] == nil {
			return "InvalidRequest"
		}
		if op.typ == "AWS::S3::Bucket" { // what AWS adds itself
			props["BucketName"] = op.id
			props["Arn"] = "arn:aws:s3:::" + op.id
			props["OwnershipControls"] = map[string]any{"Rules": []any{map[string]any{"ObjectOwnership": "BucketOwnerEnforced"}}}
		}
		if op.typ == "AWS::EC2::VPCEndpoint" {
			if code := c.endpoint(op.id, props); code != "" {
				return code
			}
		}
		c.resources[key] = &Resource{Type: op.typ, ID: op.id, Account: op.account, Properties: props}
	case "UPDATE":
		var patch []struct {
			Op, Path string
			Value    any
		}
		if err := json.Unmarshal([]byte(op.body), &patch); err != nil {
			return "InvalidRequest"
		}
		for _, p := range patch {
			name := strings.TrimPrefix(p.Path, "/")
			if name == primary(op.typ)[0] || op.typ == "AWS::EC2::VPCEndpoint" && (name == "VpcId" || name == "ServiceName") {
				return "NotUpdatable"
			}
			if p.Op == "remove" {
				if _, there := res.Properties[name]; !there {
					return "InvalidRequest"
				}
				delete(res.Properties, name)
				continue
			}
			res.Properties[name] = p.Value
		}
		if op.typ == "AWS::EC2::VPCEndpoint" {
			return c.endpoint(op.id, res.Properties)
		}
	case "DELETE":
		if res.InUse {
			return "GeneralServiceException"
		}
		delete(c.resources, key)
	}
	return planned
}
