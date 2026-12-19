package aws_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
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

const record = "AWS::Route53::RecordSet"

func startDNS(t *testing.T) harness {
	t.Helper()
	h := start(t, aws.Options{})
	h.cloud.AddZone("Z1", account, "example.com")
	return h
}

func a(name string, ttl any, values ...any) map[string]any {
	return map[string]any{"HostedZoneId": "Z1", "Name": name, "Type": "A", "TTL": ttl, "ResourceRecords": values}
}

// settled applies until the change has reached every server.
func (h harness) settled(req provider.Request) provider.Result {
	h.Helper()
	for range 50 {
		res, err := h.p.Apply(context.Background(), req)
		if err != nil {
			h.Fatalf("%s: %v", req.Operation, err)
		}
		if !res.InProgress {
			return res
		}
		req.Repeat = req.Operation == provider.OpCreate
		time.Sleep(20 * time.Millisecond)
	}
	h.Fatal("still in progress")
	return provider.Result{}
}

func TestDNSContract(t *testing.T) {
	h := startDNS(t)
	h.cloud.Takes = 250 * time.Millisecond
	providertest.Contract(t, h.p, record, map[string]any{"account": account, "region": "global"}, func(version int) map[string]any {
		return a("ledger.example.com", json.Number(fmt.Sprint(version*60)), "10.0.0.1")
	})
	if got := strings.Join(h.cloud.DNSChanges(), "; "); got != "CREATE A; UPSERT A; DELETE A" {
		t.Errorf("changes: %s", got)
	}
	if got := h.cloud.Records("Z1"); len(got) != 0 {
		t.Errorf("left in the zone: %v", got)
	}
}

// Every kind of record is found again, as it was made.
func TestDNSRecordKinds(t *testing.T) {
	h := startDNS(t)
	var kept []provider.Request
	weighted := func(set string) map[string]any {
		p := a("api.example.com", "60", "10.0.0.1")
		p["SetIdentifier"], p["Weight"] = set, json.Number("10")
		return p
	}
	for name, props := range map[string]map[string]any{
		"apex, and a text TTL": a("Example.com.", "300", "10.0.0.2", "10.0.0.1"),
		"wildcard":             a("*.example.com", json.Number("300"), "10.0.0.1"),
		"weighted blue":        weighted("blue"),
		"weighted green":       weighted("green"),
		"weighted red":         weighted("red"),
		"cname":                {"HostedZoneId": "/hostedzone/Z1", "Name": "www.example.com", "Type": "CNAME", "TTL": "60", "ResourceRecords": []any{"example.com"}},
		"alias": {"HostedZoneId": "Z1", "Name": "cdn.example.com", "Type": "A", "Comment": "to the CDN",
			"AliasTarget": map[string]any{"DNSName": "D1.CloudFront.net", "HostedZoneId": "Z2FDTNDATAQYW2", "EvaluateTargetHealth": false}},
	} {
		t.Run(name, func(t *testing.T) {
			h := harness{t, h.cloud, h.p, h.log}
			req := create(record, props)
			res := h.settled(req)
			before := len(h.cloud.DNSChanges())
			// The same again finds it as it should be, and sends nothing.
			if again := h.settled(update(req, res.ExternalID, props)); again.ExternalID != res.ExternalID || len(h.cloud.DNSChanges()) != before {
				t.Errorf("want nothing to do: %v, then %v; %v", res, again, h.cloud.DNSChanges())
			}
			del := update(req, res.ExternalID, nil)
			del.Operation = provider.OpDelete
			if _, err := h.p.Read(context.Background(), del); err != nil {
				t.Errorf("read: %v", err)
			}
			if strings.HasPrefix(name, "weighted") {
				kept = append(kept, del)
				return
			}
			if _, err := h.p.Delete(context.Background(), del); err != nil {
				t.Errorf("delete: %v", err)
			}
		})
	}
	for _, req := range kept { // all three at once: more than one page
		if res, err := h.p.Read(context.Background(), req); err != nil || res.ExternalID != req.ExternalID {
			t.Errorf("read %s: %v %v", req.ExternalID, res, err)
		}
	}
	if got := h.cloud.Records("Z1"); len(got) != 3 {
		t.Errorf("want the three weighted records: %v", got)
	}
}

// A record that is there before we make it is never taken over, not even when
// it is just what we want.
func TestDNSNeverTakesOver(t *testing.T) {
	h := startDNS(t)
	ttl := int64(60)
	h.cloud.WithZone("Z1", func(all *[]awstest.DNSRecord) {
		*all = append(*all, awstest.DNSRecord{Name: "ledger.example.com.", Type: "A", TTL: &ttl, Values: []string{"10.9.9.9"}})
	})
	for _, address := range []string{"10.9.9.9", "10.0.0.1"} {
		h.fails(create(record, a("ledger.example.com", "60", address)), provider.ActionRequired, "RESOURCE_ALREADY_EXISTS")
	}
	// On a repeat only the very same record can be what an earlier try made.
	again := create(record, a("ledger.example.com", "60", "10.0.0.1"))
	again.Repeat = true
	if _, pe := h.fails(again, provider.ActionRequired, "RESOURCE_ALREADY_EXISTS"); pe.Unsettled {
		t.Error("that is certain")
	}
	if got := strings.Join(h.cloud.Records("Z1"), "; "); got != "A ledger.example.com. 10.9.9.9" || len(h.cloud.DNSChanges()) != 0 {
		t.Errorf("records: %s", got)
	}
}

// A create or a delete whose answer is lost is recognised by the name.
func TestDNSLostAnswer(t *testing.T) {
	h := startDNS(t)
	req := create(record, a("ledger.example.com", "60", "10.0.0.1"))
	h.cloud.LoseNext("ChangeResourceRecordSets") // the SDK tries again at once, and Route 53 says it exists
	res := h.settled(req)
	// The same when this program restarted since.
	restarted := harness{t, h.cloud, aws.New(aws.Options{}, slog.New(slog.DiscardHandler)), h.log}
	req.Repeat = true
	if again := restarted.settled(req); again.ExternalID != res.ExternalID {
		t.Errorf("%v, then %v", res, again)
	}
	if got := h.cloud.DNSChanges(); len(got) != 1 {
		t.Errorf("want one change: %v", got)
	}

	del := update(req, res.ExternalID, nil)
	del.Operation = provider.OpDelete
	h.cloud.LoseNext("ChangeResourceRecordSets")
	if _, err := h.p.Delete(context.Background(), del); err != nil {
		t.Errorf("delete: %v", err)
	}
	if got := h.cloud.Records("Z1"); len(got) != 0 {
		t.Errorf("left: %v", got)
	}
}

func TestDNSFailures(t *testing.T) {
	h := startDNS(t)
	bad := func(change func(map[string]any)) provider.Request {
		p := a("ledger.example.com", "60", "10.0.0.1")
		change(p)
		return create(record, p)
	}
	h.fails(bad(func(p map[string]any) { delete(p, "HostedZoneId") }), provider.Invalid, "DNS_RECORD_INVALID")
	h.fails(bad(func(p map[string]any) { p["Colour"] = "red" }), provider.Invalid, "DNS_RECORD_INVALID")
	h.fails(bad(func(p map[string]any) { p["TTL"] = "soon" }), provider.Invalid, "DNS_RECORD_INVALID")
	h.fails(bad(func(p map[string]any) { p["HostedZoneId"] = "Z9" }), provider.ActionRequired, "AWS_NO_SUCH_HOSTED_ZONE")
	h.fails(bad(func(p map[string]any) { p["Name"] = "ledger.other.org" }), provider.Invalid, "AWS_INVALID_CHANGE_BATCH")
	if !strings.Contains(h.log.String(), "not permitted in zone") {
		t.Error("Route 53's own words must be in the log")
	}
	for range 3 { // the SDK tries three times
		h.cloud.RefuseNext("ChangeResourceRecordSets", "PriorRequestNotComplete")
	}
	h.fails(bad(func(map[string]any) {}), provider.Transient, "AWS_PRIOR_REQUEST_NOT_COMPLETE")

	req := bad(func(map[string]any) {})
	id := h.settled(req).ExternalID
	h.fails(update(req, id, a("renamed.example.com", "60", "10.0.0.1")), provider.Invalid, "REPLACE_NOT_SUPPORTED")

	// Deleted by hand: gone, and it can be made again.
	h.cloud.WithZone("Z1", func(all *[]awstest.DNSRecord) {
		*all = slices.DeleteFunc(*all, func(r awstest.DNSRecord) bool { return r.Type == "A" })
	})
	if _, err := h.p.Read(context.Background(), update(req, id, nil)); err != provider.ErrNotFound {
		t.Errorf("read: %v", err)
	}
	req.Token = uuid.NewString()
	h.settled(req)
	if got := h.cloud.Records("Z1"); len(got) != 1 {
		t.Errorf("records: %v", got)
	}
}

// A record is done once every Route 53 server has it, not when it is accepted.
func TestDNSWaitsForEveryServer(t *testing.T) {
	h := startDNS(t)
	h.cloud.Takes = time.Minute
	req := create(record, a("ledger.example.com", "60", "10.0.0.1"))
	for range 2 {
		if res, err := h.p.Apply(context.Background(), req); err != nil || !res.InProgress {
			t.Errorf("want in progress: %+v %v", res, err)
		}
	}
	if got := h.cloud.DNSChanges(); len(got) != 1 {
		t.Errorf("want one change: %v", got)
	}
}

// Without its zone a record is gone, so its intent can be deleted.
func TestDNSZoneGone(t *testing.T) {
	h := startDNS(t)
	req := create(record, a("ledger.example.com", "60", "10.0.0.1"))
	del := update(req, h.settled(req).ExternalID, nil)
	del.Operation = provider.OpDelete
	h.cloud.DeleteZone("Z1")
	if _, err := h.p.Read(context.Background(), del); err != provider.ErrNotFound {
		t.Errorf("read: %v", err)
	}
	if _, err := h.p.Delete(context.Background(), del); err != nil {
		t.Errorf("delete: %v", err)
	}
}
