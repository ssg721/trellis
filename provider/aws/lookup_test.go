package aws_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws"
	"github.com/ssg721/trellis/provider/aws/awstest"
	"github.com/ssg721/trellis/provider/providertest"
)

const (
	sqs    = "com.amazonaws.us-east-1.sqs"
	subnet = "AWS::EC2::Subnet"
	group  = "AWS::EC2::SecurityGroup"
	zone   = "AWS::Route53::HostedZone"
)

func startNetwork(t *testing.T) harness {
	t.Helper()
	h := start(t, aws.Options{})
	h.cloud.Network(account, "example.com")
	return h
}

func (h harness) lookup(typ, before string, want map[string]any) (provider.Result, error) {
	return h.p.Lookup(context.Background(), provider.Request{NodeID: uuid.New(), Operation: provider.OpLookup, Type: typ, Target: target, Properties: want, ExternalID: before})
}

func (h harness) finds(typ, before, ids string, want map[string]any) provider.Result {
	h.Helper()
	res, err := h.lookup(typ, before, want)
	if err != nil || res.ExternalID != ids {
		h.Errorf("%v: want %s, got %s %v", want, ids, res.ExternalID, err)
	}
	return res
}

func (h harness) misses(typ, code string, want map[string]any) {
	h.Helper()
	_, err := h.lookup(typ, "", want)
	if pe := provider.Classify(err); err == nil || pe.Code != code || strings.Contains(pe.Message, "subnet-") || strings.Contains(pe.Message, account) {
		h.Errorf("%v: want %s, got %v", want, code, err)
	}
}

func TestFindSubnets(t *testing.T) {
	h := startNetwork(t)
	all := map[string]any{"name_contains": "private"}
	out := h.finds(subnet, "", "subnet-1,subnet-2,subnet-3", all).Outputs // not subnet-5: another account's, shared
	if out["VpcId"] != "vpc-1" || fmt.Sprint(out["Ids"]) != "[subnet-1 subnet-2 subnet-3]" || fmt.Sprint(out["AvailabilityZones"]) != "[us-east-1a us-east-1a us-east-1b]" {
		t.Errorf("outputs: %v", out)
	}
	forEndpoint := map[string]any{"name_contains": "PRIVATE", "one_per_zone": true, "for_endpoint_service": sqs}
	h.finds(subnet, "", "subnet-1,subnet-3", forEndpoint)
	h.finds(subnet, "subnet-2,subnet-3", "subnet-2,subnet-3", forEndpoint) // what works stays

	h.cloud.AddEndpointService("only-b", "us-east-1b")
	h.cloud.AddEndpointService("only-f", "us-east-1f")
	h.finds(subnet, "", "subnet-3", map[string]any{"name_contains": "private", "for_endpoint_service": "only-b"})
	h.misses(subnet, "NO_COMMON_ZONE", map[string]any{"name_contains": "private", "for_endpoint_service": "only-f"})
	h.misses(subnet, "AWS_INVALID_SERVICE_NAME", map[string]any{"name_contains": "private", "for_endpoint_service": "nope"})
	h.misses(subnet, "SUBNETS_NOT_FOUND", map[string]any{"name_contains": "database"})
	h.misses(subnet, "LOOKUP_INVALID", map[string]any{"name_contains": ""})
	h.misses(subnet, "LOOKUP_INVALID", map[string]any{"name_contains": "private", "one_per_az": true}) // misspelt

	h.cloud.AddSubnet(awstest.Subnet{ID: "subnet-9", Name: "dev-private-a", VPC: "vpc-2", Zone: "us-east-1a", Account: account})
	h.misses(subnet, "SUBNETS_IN_SEVERAL_VPCS", all)
	h.finds(subnet, "", "subnet-9", map[string]any{"name_contains": "dev-private"})
}

func TestFindSecurityGroups(t *testing.T) {
	h := startNetwork(t)
	h.cloud.AddSecurityGroup(awstest.SecurityGroup{ID: "sg-0", Name: "web", VPC: "vpc-1"})
	h.finds(group, "", "sg-1", map[string]any{"names": []any{"endpoints"}, "vpc": "vpc-1"}) // not vpc-2's
	h.finds(group, "", "sg-0,sg-1", map[string]any{"names": []any{"endpoints", "web"}, "vpc": "vpc-1"})
	h.misses(group, "SECURITY_GROUP_NOT_FOUND", map[string]any{"names": []any{"endpoints", "gone"}, "vpc": "vpc-1"})
	h.misses(group, "SECURITY_GROUP_NOT_FOUND", map[string]any{"names": []any{"end*"}, "vpc": "vpc-1"})
	h.misses(group, "LOOKUP_INVALID", map[string]any{"names": []any{"endpoints"}})
	h.misses(group, "LOOKUP_INVALID", map[string]any{"names": []any{}, "vpc": "vpc-1"})
}

func TestFindHostedZone(t *testing.T) {
	h := startNetwork(t)
	h.cloud.AddZone("ZSUB", account, "dev.example.com")
	h.cloud.AddZone("ZOTHERS", "999999999999", "other.org")
	want := map[string]any{"name": "Example.com.", "vpc": "vpc-1"}
	h.finds(zone, "", "Z1", want)
	h.misses(zone, "HOSTED_ZONE_NOT_FOUND", map[string]any{"name": "other.org", "vpc": "vpc-1"})
	h.misses(zone, "HOSTED_ZONE_NOT_FOUND", map[string]any{"name": "ample.com", "vpc": "vpc-1"})

	// Asked for a new record, a name in use stops it: once, not when it is
	// looked at again with the record made.
	h.settled(create(record, map[string]any{"HostedZoneId": "Z1", "Name": "old.example.com", "Type": "CNAME", "TTL": "60", "ResourceRecords": []any{"x.org"}}))
	h.settled(create(record, map[string]any{"HostedZoneId": "Z1", "Name": "text.example.com", "Type": "TXT", "TTL": "60", "ResourceRecords": []any{`"x"`}}))
	forNew := func(name string) map[string]any {
		return map[string]any{"name": "example.com", "vpc": "vpc-1", "for_new_record": name}
	}
	h.misses(zone, "DNS_NAME_TAKEN", forNew("old.example.com"))
	h.finds(zone, "Z1", "Z1", forNew("old.example.com"))
	h.finds(zone, "", "Z1", forNew("text.example.com"))
	h.finds(zone, "", "Z1", forNew("new.example.com"))

	// A public and a private zone of one name: the one this VPC sees.
	h.cloud.AddPrivateZone("ZPRIVATE2", account, "example.com", "vpc-2")
	h.misses(zone, "HOSTED_ZONE_AMBIGUOUS", want)
	h.cloud.AddPrivateZone("ZPRIVATE1", account, "example.com", "vpc-1", "vpc-7")
	h.finds(zone, "", "ZPRIVATE1", want)
}

func TestLookupFailures(t *testing.T) {
	h := startNetwork(t)
	h.misses("AWS::S3::Bucket", "LOOKUP_NOT_SUPPORTED", map[string]any{"name": "x"})
	h.cloud.RefuseNext("DescribeSubnets", "UnauthorizedOperation")
	h.misses(subnet, "AWS_UNAUTHORIZED_OPERATION", map[string]any{"name_contains": "private"})
	if len(h.cloud.Operations()) > 0 {
		t.Error("a lookup must not change anything")
	}
}

func endpoint(subnets ...any) map[string]any {
	return map[string]any{"VpcEndpointType": "Interface", "ServiceName": sqs, "VpcId": "vpc-1",
		"SubnetIds": subnets, "SecurityGroupIds": []any{"sg-1"}, "PrivateDnsEnabled": false}
}

func TestEndpoint(t *testing.T) {
	h := startNetwork(t)
	providertest.Contract(t, h.p, "AWS::EC2::VPCEndpoint", target, func(version int) map[string]any {
		if version == 1 {
			return endpoint("subnet-1", "subnet-3")
		}
		return endpoint("subnet-3")
	})
	// The name for the whole region, not one zone's, in an alias's two parts.
	out := h.apply(create("AWS::EC2::VPCEndpoint", endpoint("subnet-1", "subnet-3"))).Outputs
	if out["DnsHostedZoneId"] != "ZENDPOINTS" || out["DnsName"] != fmt.Sprint(out["Id"])+"-x1.sqs.us-east-1.vpce.amazonaws.com" {
		t.Errorf("outputs: %v", out)
	}
	h.fails(create("AWS::EC2::VPCEndpoint", endpoint("subnet-1", "subnet-2")), provider.Invalid, "AWS_INVALID_REQUEST") // one zone twice
}
