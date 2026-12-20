package e2e

import (
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ssg721/trellis/provider/aws/awstest"
)

// These checks run the intent type in templates/, as it is published.

const sqsEndpoint = `{"definition":"interface-endpoint","team":"payments","name":"sqs","vars":{
	"account":"111111111111","region":"us-east-1","service_name":"com.amazonaws.us-east-1.sqs",
	"dns_name":"sqs","security_groups":["endpoints"],
	"environment":"test-instance","business_unit":"payments",
	"tenant":"test-tenant","orgId":"test-org","endpoint_type":"interface"}}`

func startEndpoint(t *testing.T) *env {
	t.Helper()
	return newEnv(t, filepath.Join(repoRoot, "templates/interface-endpoint.yaml")).serve()
}

// theEndpoint returns the one endpoint in the stand-in, and its subnets.
func theEndpoint(t *testing.T, c *awstest.Cloud) (awstest.Resource, string) {
	t.Helper()
	have := inAWS(c)
	if len(have) != 1 {
		t.Fatalf("want one endpoint in AWS, have %v", have)
	}
	for _, r := range have {
		var subnets []string
		for _, s := range r.Properties["SubnetIds"].([]any) {
			subnets = append(subnets, s.(string))
		}
		sort.Strings(subnets)
		return r, strings.Join(subnets, ",")
	}
	panic("unreachable")
}

func TestInterfaceEndpoint(t *testing.T) {
	e := startEndpoint(t)
	cloud := e.serveAWS("111111111111")
	cloud.Network("111111111111", "trellis.internal")
	e.run("trellis-reconciler", "TRELLIS_REFRESH_INTERVAL=1s")

	id := e.post(sqsEndpoint).want(t, http.StatusAccepted).str("id")
	out := e.waitReady(id).body["outputs"].(map[string]any)
	ep, subnets := theEndpoint(t, cloud)
	if subnets != "subnet-1,subnet-3" || ep.Properties["VpcId"] != "vpc-1" || ep.Properties["PrivateDnsEnabled"] != false {
		t.Errorf("endpoint: %v", ep.Properties)
	}
	if groups := ep.Properties["SecurityGroupIds"].([]any); len(groups) != 1 || groups[0] != "sg-1" {
		t.Errorf("security groups: %v", groups)
	}
	regional := ep.ID + "-x1.sqs.us-east-1.vpce.amazonaws.com"
	if out["dns_name"] != "sqs.trellis.internal" || out["endpoint_id"] != ep.ID || out["endpoint_dns_name"] != regional {
		t.Errorf("outputs: %v", out)
	}
	cloud.WithZone("Z1", func(all *[]awstest.DNSRecord) {
		if len(*all) != 1 || (*all)[0].Name != "sqs.trellis.internal." || (*all)[0].Alias == nil || (*all)[0].Alias.DNSName != regional+"." || (*all)[0].Alias.HostedZoneId != "ZENDPOINTS" {
			t.Errorf("records: %+v", *all)
		}
	})

	// A new subnet in a zone that has one leaves the endpoint alone. When
	// the one in use stops matching, the endpoint moves to what is left.
	cloud.AddSubnet(awstest.Subnet{ID: "subnet-0", Name: "a-private", VPC: "vpc-1", Zone: "us-east-1a", Account: "111111111111"})
	time.Sleep(2500 * time.Millisecond)
	if _, subnets := theEndpoint(t, cloud); subnets != "subnet-1,subnet-3" {
		t.Errorf("a new subnet moved the endpoint: %s", subnets)
	}
	cloud.RenameSubnet("subnet-1", "retired")
	eventually(t, "the endpoint to follow the subnets", 20*time.Second, func() bool {
		_, subnets := theEndpoint(t, cloud)
		return subnets == "subnet-0,subnet-3"
	})

	// Deleting the intent removes what it made, and only that.
	before := len(cloud.Operations())
	e.doWith(http.MethodDelete, "/v1/intents/"+id, `"1"`, "").want(t, http.StatusAccepted)
	eventually(t, "the intent to be gone", 20*time.Second, func() bool {
		return e.do(http.MethodGet, "/v1/intents/"+id, "").status == http.StatusNotFound
	})
	if got := cloud.Operations()[before:]; len(got) != 1 || got[0] != "DELETE AWS::EC2::VPCEndpoint" {
		t.Errorf("deleted: %v", got)
	}
	if got := cloud.Records("Z1"); len(got) != 0 {
		t.Errorf("records left: %v", got)
	}
}

// What an intent looks up may not exist yet. It says what is missing, makes
// nothing, and goes on once somebody has made it.
func TestInterfaceEndpointWaitsForWhatItLooksUp(t *testing.T) {
	e := startEndpoint(t)
	cloud := e.serveAWS("111111111111")
	cloud.Network("111111111111", "trellis.internal")
	e.run("trellis-reconciler")
	id := e.post(strings.Replace(sqsEndpoint, `["endpoints"]`, `["endpoints","monitoring"]`, 1)).want(t, http.StatusAccepted).str("id")
	if r := e.waitStatus(id, "blocked"); !strings.Contains(r.raw, "SECURITY_GROUP_NOT_FOUND") {
		t.Errorf("want the reason: %s", r.raw)
	}
	if got := cloud.Operations(); len(got) != 0 {
		t.Errorf("made too early: %v", got)
	}
	cloud.AddSecurityGroup(awstest.SecurityGroup{ID: "sg-3", Name: "monitoring", VPC: "vpc-1"})
	e.retry(id)
	e.waitReady(id)
	if ep, _ := theEndpoint(t, cloud); len(ep.Properties["SecurityGroupIds"].([]any)) != 2 {
		t.Errorf("security groups: %v", ep.Properties["SecurityGroupIds"])
	}
}

// make run and make up use the fake cloud: the intent type works there too.
func TestInterfaceEndpointInTheFakeCloud(t *testing.T) {
	e := startEndpoint(t)
	e.run("trellis-reconciler")
	id := e.post(sqsEndpoint).want(t, http.StatusAccepted).str("id")
	if out := e.waitReady(id).body["outputs"].(map[string]any); out["dns_name"] != "sqs.trellis.internal" {
		t.Errorf("outputs: %v", out)
	}
	if got := e.fakeTypes(); got != "AWS::EC2::VPCEndpoint,AWS::Route53::RecordSet" {
		t.Errorf("made: %s", got)
	}

	// Vars that decide where it is and what it is can't change.
	r := e.doWith(http.MethodPut, "/v1/intents/"+id, `"1"`, strings.Replace(sqsEndpoint, `"dns_name":"sqs"`, `"dns_name":"queue"`, 1))
	if r.status != http.StatusBadRequest && r.status != http.StatusConflict || !strings.Contains(r.raw, "IMMUTABLE_FIELD") {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

// What somebody changes by hand is put back; what they delete is made again,
// and the DNS record follows the new endpoint.
func TestInterfaceEndpointIsKeptAsAsked(t *testing.T) {
	e := startEndpoint(t)
	cloud := e.serveAWS("111111111111")
	cloud.Network("111111111111", "trellis.internal")
	cloud.AddSecurityGroup(awstest.SecurityGroup{ID: "sg-3", Name: "open", VPC: "vpc-1"})
	e.run("trellis-reconciler", "TRELLIS_REFRESH_INTERVAL=1s")
	id := e.post(sqsEndpoint).want(t, http.StatusAccepted).str("id")
	e.waitReady(id)
	first, _ := theEndpoint(t, cloud)

	// AWS lists things in another order: no change, nothing sent.
	quiet := len(cloud.Operations())
	setEndpoint(cloud, "SubnetIds", []any{"subnet-3", "subnet-1"})
	time.Sleep(2500 * time.Millisecond)
	if got := cloud.Operations()[quiet:]; len(got) != 0 {
		t.Errorf("sent without a change: %v", got)
	}

	setEndpoint(cloud, "SecurityGroupIds", []any{"sg-3"})
	eventually(t, "the security group to be put back", 20*time.Second, func() bool {
		ep, _ := theEndpoint(t, cloud)
		groups := ep.Properties["SecurityGroupIds"].([]any)
		return len(groups) == 1 && groups[0] == "sg-1"
	})
	if got := cloud.Operations()[quiet:]; len(got) != 1 {
		t.Errorf("want one repair: %v", got)
	}

	target := func() (name string) {
		cloud.WithZone("Z1", func(all *[]awstest.DNSRecord) {
			if len(*all) == 1 {
				name = (*all)[0].Alias.DNSName
			}
		})
		return name
	}
	right := target()
	cloud.WithZone("Z1", func(all *[]awstest.DNSRecord) {
		(*all)[0].Alias = &awstest.DNSAlias{HostedZoneId: "ZX", DNSName: "elsewhere.example.org."}
	})
	eventually(t, "the DNS record to be put back", 20*time.Second, func() bool { return target() == right })

	cloud.With(func(all map[string]*awstest.Resource) { delete(all, "AWS::EC2::VPCEndpoint "+first.ID) })
	eventually(t, "a new endpoint, and the record to point at it", 40*time.Second, func() bool {
		have := inAWS(cloud)
		for _, r := range have {
			return r.ID != first.ID && strings.HasPrefix(target(), r.ID+"-")
		}
		return false
	})
	e.waitReady(id)
}

func setEndpoint(c *awstest.Cloud, property string, value any) {
	c.With(func(all map[string]*awstest.Resource) {
		for _, r := range all {
			r.Properties[property] = value
		}
	})
}

// An endpoint costs money, so it isn't made before its DNS name can be.
func TestInterfaceEndpointChecksItsNameFirst(t *testing.T) {
	e := startEndpoint(t)
	cloud := e.serveAWS("111111111111")
	cloud.Network("111111111111", "trellis.internal")
	e.run("trellis-reconciler", "TRELLIS_REFRESH_INTERVAL=1s")
	e.waitReady(e.post(sqsEndpoint).want(t, http.StatusAccepted).str("id"))

	for name, code := range map[string]string{"taken": "DNS_NAME_TAKEN", "nozone": "HOSTED_ZONE_NOT_FOUND"} {
		body := strings.Replace(sqsEndpoint, `"name":"sqs"`, `"name":"`+name+`"`, 1)
		if name == "nozone" {
			body = strings.Replace(body, `"dns_name":"sqs"`, `"dns_name":"sqs","zone_name":"not.there"`, 1)
		}
		id := e.post(body).want(t, http.StatusAccepted).str("id")
		if r := e.waitStatus(id, "blocked"); !strings.Contains(r.raw, code) {
			t.Errorf("%s: want %s: %s", name, code, r.raw)
		}
	}
	time.Sleep(1500 * time.Millisecond)
	theEndpoint(t, cloud) // still only the first one's
}

// Something it depends on changes while AWS is still making the endpoint.
// The create is finished as it was asked for, and the change follows.
func TestInterfaceEndpointChangeDuringCreate(t *testing.T) {
	e := startEndpoint(t)
	cloud := e.serveAWS("111111111111")
	cloud.Network("111111111111", "trellis.internal")
	cloud.Takes = 4 * time.Second
	e.run("trellis-reconciler", "TRELLIS_REFRESH_INTERVAL=1s")
	id := e.post(sqsEndpoint).want(t, http.StatusAccepted).str("id")
	eventually(t, "the create to reach AWS", 20*time.Second, func() bool { return len(cloud.Operations()) == 1 })
	cloud.RenameSubnet("subnet-1", "retired")
	eventually(t, "the endpoint to have the subnets that match now", 60*time.Second, func() bool {
		if len(inAWS(cloud)) == 0 {
			return false
		}
		_, subnets := theEndpoint(t, cloud)
		return subnets == "subnet-2,subnet-3"
	})
	if got := strings.Join(cloud.Operations(), ", "); got != "CREATE AWS::EC2::VPCEndpoint, UPDATE AWS::EC2::VPCEndpoint" {
		t.Errorf("want one create and one update: %s", got)
	}
	e.waitReady(id)
}
