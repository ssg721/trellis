package aws_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws"
	"github.com/ssg721/trellis/provider/aws/awstest"
	"github.com/ssg721/trellis/provider/providertest"
)

const (
	bucket  = "AWS::S3::Bucket"
	policy  = "AWS::S3::BucketPolicy"
	account = "111111111111"
)

var target = map[string]any{"account": account, "region": "us-east-1"}

type harness struct {
	*testing.T
	cloud *awstest.Cloud
	p     provider.Provider
	log   *bytes.Buffer
}

func start(t *testing.T, opts aws.Options) harness {
	t.Helper()
	cloud, log := awstest.New(), &bytes.Buffer{}
	srv := httptest.NewServer(cloud)
	t.Cleanup(srv.Close)
	t.Setenv("AWS_ENDPOINT_URL", srv.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIA"+account)
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_CONFIG_FILE", "/nonexistent")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/nonexistent")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	return harness{t, cloud, aws.New(opts, slog.New(slog.NewTextHandler(log, nil))), log}
}

func create(typ string, props map[string]any) provider.Request {
	return provider.Request{NodeID: uuid.New(), DesiredVersion: 1, Operation: provider.OpCreate, Token: uuid.NewString(),
		Type: typ, Target: target, Properties: props}
}

// update follows req with other properties.
func update(req provider.Request, id string, props map[string]any) provider.Request {
	next := req
	next.Operation, next.Token, next.ExternalID = provider.OpUpdate, uuid.NewString(), id
	next.Previous = provider.Settings{Properties: req.Properties, Tags: req.Tags}
	next.Properties = props
	return next
}

func (h harness) apply(req provider.Request) provider.Result {
	h.Helper()
	res, err := h.p.Apply(context.Background(), req)
	if err != nil || res.InProgress {
		h.Fatalf("%s: %+v %v", req.Operation, res, err)
	}
	return res
}

// fails applies req and returns its error, which must never name a resource
// or an account.
func (h harness) fails(req provider.Request, class provider.Class, code string) (provider.Result, *provider.Error) {
	h.Helper()
	res, err := h.p.Apply(context.Background(), req)
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Class != class || pe.Code != code {
		h.Fatalf("want %s %s, got %+v %v", class, code, res, err)
	}
	if strings.Contains(pe.Message, "ledger") || strings.Contains(pe.Message, account) {
		h.Errorf("users would see a name: %s", pe.Message)
	}
	return res, pe
}

func (h harness) get(typ, id string) map[string]any {
	var out map[string]any
	h.cloud.With(func(all map[string]*awstest.Resource) {
		if r := all[typ+" "+id]; r != nil {
			out = r.Properties
		}
	})
	return out
}

func TestContract(t *testing.T) {
	for name, takes := range map[string]time.Duration{"quick": 0, "slow": 250 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			h := start(t, aws.Options{})
			h.cloud.Takes = takes
			providertest.Contract(t, h.p, bucket, target, func(version int) map[string]any {
				return map[string]any{"BucketName": "ledger", "LifecycleConfiguration": map[string]any{"Days": json.Number(string(rune('0' + version)))}}
			})
			if got := h.cloud.Operations(); len(got) != 3 {
				t.Errorf("want one create, one update and one delete in AWS, got %v", got)
			}
		})
	}
}

// Nothing AWS already has is ever taken over, changed or deleted.
func TestOnlyTouchesItsOwn(t *testing.T) {
	h := start(t, aws.Options{})
	ctx := context.Background()
	h.cloud.Put(awstest.Resource{Type: bucket, ID: "ledger", Account: account, Properties: map[string]any{"BucketName": "ledger", "Owner": "finance"}})
	h.fails(create(bucket, map[string]any{"BucketName": "ledger", "X": true}), provider.ActionRequired, "RESOURCE_ALREADY_EXISTS")

	// In another account: names are global, and AWS won't even show it.
	h.cloud.Put(awstest.Resource{Type: bucket, ID: "ledger2", Account: "999999999999"})
	h.fails(create(bucket, map[string]any{"BucketName": "ledger2"}), provider.ActionRequired, "RESOURCE_ALREADY_EXISTS")

	// A policy can't be tagged, so one that exists is never assumed to be ours.
	h.cloud.Put(awstest.Resource{Type: policy, ID: "ledger", Account: account, Properties: map[string]any{"Bucket": "ledger", "PolicyDocument": "theirs"}})
	h.fails(create(policy, map[string]any{"Bucket": "ledger", "PolicyDocument": "ours"}), provider.ActionRequired, "RESOURCE_ALREADY_EXISTS")

	// Ours, until somebody removes or replaces it.
	req := create(bucket, map[string]any{"BucketName": "ours"})
	id := h.apply(req).ExternalID
	h.get(bucket, id)["Tags"] = []any{map[string]any{"Key": "trellis:node_id", "Value": uuid.NewString()}}
	h.fails(update(req, id, map[string]any{"BucketName": "ours", "X": true}), provider.ActionRequired, "RESOURCE_NOT_OURS")
	del := update(req, id, nil)
	del.Operation = provider.OpDelete
	for what, call := range map[string]func(context.Context, provider.Request) (provider.Result, error){"delete": h.p.Delete, "read": h.p.Read} {
		if _, err := call(ctx, del); provider.Classify(err).Code != "RESOURCE_NOT_OURS" {
			t.Errorf("%s: %v", what, err)
		}
	}

	if h.get(bucket, "ledger")["Owner"] != "finance" || h.get(bucket, "ledger")["X"] != nil || h.get(policy, "ledger")["PolicyDocument"] != "theirs" || h.get(bucket, "ours") == nil {
		t.Error("something that isn't ours was changed")
	}
}

// An update sends only what changed, drops what was taken out, and keeps
// what AWS or other people added.
func TestUpdateChangesOnlyWhatItShould(t *testing.T) {
	h := start(t, aws.Options{})
	req := create(bucket, map[string]any{"BucketName": "ledger", "A": "1", "B": map[string]any{"x": true}, "L": []any{"p", "q"}})
	req.Tags = map[string]any{"team": "payments", "old": "x"}
	id := h.apply(req).ExternalID
	now := h.get(bucket, id)
	now["Tags"] = append(now["Tags"].([]any), map[string]any{"Key": "cost", "Value": "42"}, map[string]any{"Key": "aws:made-by", "Value": "aws"})
	now["L"] = []any{"q", "p"} // AWS lists it another way

	// The same again: nothing to do, nothing sent.
	h.apply(update(req, id, req.Properties))
	if got := h.cloud.Operations(); len(got) != 1 {
		t.Fatalf("an update without a change was sent: %v", got)
	}

	next := update(req, id, map[string]any{"BucketName": "ledger", "B": map[string]any{"x": false}, "L": []any{"q", "p"}})
	next.Tags = map[string]any{"team": "risk"}
	out := h.apply(next).Outputs
	now = h.get(bucket, id)
	if _, there := now["A"]; there {
		t.Error("a setting taken out of the request is still there")
	}
	if now["B"].(map[string]any)["x"] != false || now["OwnershipControls"] == nil {
		t.Errorf("want B changed and AWS's own settings kept: %v", now)
	}
	tags := map[any]any{}
	for _, x := range now["Tags"].([]any) {
		tags[x.(map[string]any)["Key"]] = x.(map[string]any)["Value"]
	}
	if tags["team"] != "risk" || tags["cost"] != "42" || tags["trellis:node_id"] != req.NodeID.String() || tags["old"] != nil || tags["aws:made-by"] != nil {
		t.Errorf("tags: %v", tags)
	}
	if out["Arn"] != "arn:aws:s3:::ledger" || out["Id"] != "ledger" {
		t.Errorf("outputs: %v", out)
	}

	// Order can matter, so a new order is written.
	h.apply(update(next, id, map[string]any{"BucketName": "ledger", "B": map[string]any{"x": false}, "L": []any{"p", "q"}}))
	if l := h.get(bucket, id)["L"].([]any); l[0] != "p" {
		t.Errorf("the new order wasn't written: %v", l)
	}

	h.fails(update(next, id, map[string]any{"BucketName": "renamed"}), provider.Invalid, "REPLACE_NOT_SUPPORTED")
}

// A create whose answer is lost is found again by its token.
func TestLostAnswer(t *testing.T) {
	h := start(t, aws.Options{})
	req := create(bucket, map[string]any{"A": "1"}) // no name: AWS picks one, so only the token can find it
	h.cloud.LoseNext("CreateResource")
	if _, pe := h.fails(req, provider.Transient, "AWS_UNREACHABLE"); !pe.Unsettled {
		t.Error("a lost answer must be unsettled")
	}
	req.Repeat = true

	// While it is open, an error that says nothing about it keeps it open ...
	h.cloud.RefuseNext("CreateResource", "AccessDeniedException")
	if _, pe := h.fails(req, provider.ActionRequired, "AWS_ACCESS_DENIED"); !pe.Unsettled {
		t.Error("an earlier create may still work out")
	}
	// ... until it is found.
	h.apply(req)
	if got := h.cloud.Operations(); len(got) != 1 {
		t.Errorf("made twice: %v", got)
	}
}

func TestFailures(t *testing.T) {
	h := start(t, aws.Options{})
	for code, want := range map[string]struct {
		class provider.Class
		code  string
	}{
		"AccessDenied":            {provider.ActionRequired, "AWS_ACCESS_DENIED"},
		"ServiceLimitExceeded":    {provider.ActionRequired, "AWS_SERVICE_LIMIT_EXCEEDED"},
		"InvalidRequest":          {provider.Invalid, "AWS_INVALID_REQUEST"},
		"Throttling":              {provider.Transient, "AWS_THROTTLING"},
		"GeneralServiceException": {provider.ActionRequired, "AWS_GENERAL_SERVICE"},
		"SomethingNew":            {provider.ActionRequired, "AWS_ERROR"},
	} {
		h.cloud.FailNext("CREATE", code)
		req := create(bucket, map[string]any{"BucketName": "ledger-" + strings.ToLower(code)})
		req.Repeat = true // even then: this is the answer an earlier call waited for
		if _, pe := h.fails(req, want.class, want.code); pe.Unsettled {
			t.Errorf("%s: AWS said for certain that it failed", code)
		}
		if !strings.Contains(h.log.String(), "failed on ledger-"+strings.ToLower(code)) {
			t.Errorf("%s: AWS's own words must be in the log", code)
		}
		req.Token = uuid.NewString() // as Trellis does after a certain answer
		h.apply(req)
	}

	// Made, but not right: its id is kept, so the next call is an update.
	h.cloud.FailNext("CREATE", "NotStabilized")
	res, _ := h.fails(create(bucket, map[string]any{"BucketName": "ledger-slow"}), provider.ActionRequired, "AWS_NOT_STABILIZED")
	if res.ExternalID != "ledger-slow" {
		t.Errorf("the resource it left behind is lost: %+v", res)
	}

	// A bucket with objects in it stays.
	h.cloud.With(func(all map[string]*awstest.Resource) { all[bucket+" ledger-throttling"].InUse = true })
	var node uuid.UUID
	h.cloud.With(func(all map[string]*awstest.Resource) {
		node = uuid.MustParse(all[bucket+" ledger-throttling"].Properties["Tags"].([]any)[0].(map[string]any)["Value"].(string))
	})
	_, err := h.p.Delete(context.Background(), provider.Request{NodeID: node, Operation: provider.OpDelete, Token: "d", Type: bucket, Target: target, ExternalID: "ledger-throttling"})
	if provider.Classify(err).Class != provider.ActionRequired || h.get(bucket, "ledger-throttling") == nil {
		t.Errorf("a full bucket: %v", err)
	}

	h.fails(create("AWS::No::Such", nil), provider.Invalid, "AWS_TYPE_NOT_FOUND")
}

// Credentials for another account make nothing.
func TestAccounts(t *testing.T) {
	h := start(t, aws.Options{})
	req := create(bucket, map[string]any{"BucketName": "ledger"})
	req.Target = map[string]any{"account": "222222222222", "region": "us-east-1"}
	h.fails(req, provider.ActionRequired, "AWS_WRONG_ACCOUNT")
	req.Target = map[string]any{"account": account}
	h.fails(req, provider.Invalid, "AWS_TARGET_INCOMPLETE")
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	req.Target = target
	h.fails(req, provider.ActionRequired, "AWS_CREDENTIALS")
	if len(h.cloud.Operations()) > 0 {
		t.Error("something was asked of AWS")
	}

	// With a role, each account gets its own session.
	h = start(t, aws.Options{RoleARN: "arn:aws:iam::{account}:role/trellis"})
	for _, acc := range []string{"222222222222", "333333333333"} {
		req := create(bucket, map[string]any{"BucketName": "ledger-" + acc})
		req.Target = map[string]any{"account": acc, "region": "eu-west-1"}
		h.apply(req)
	}
	var got []string
	h.cloud.With(func(all map[string]*awstest.Resource) {
		for _, r := range all {
			got = append(got, r.ID+" in "+r.Account)
		}
	})
	slices.Sort(got)
	if strings.Join(got, ", ") != "ledger-222222222222 in 222222222222, ledger-333333333333 in 333333333333" {
		t.Errorf("got %v", got)
	}
}
