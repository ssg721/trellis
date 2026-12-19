package awstest

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// The stand-in for what the provider reads from EC2, and the rules AWS has
// for interface endpoints: one subnet per zone, only zones the service
// covers, and security groups of the same VPC.

// Subnet is a pretend subnet.
type Subnet struct{ ID, Name, VPC, Zone, Account string }

// SecurityGroup is a pretend security group.
type SecurityGroup struct{ ID, Name, VPC string }

// AddSubnet adds a subnet.
func (c *Cloud) AddSubnet(s Subnet) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.subnets = append(c.subnets, s)
}

// RenameSubnet changes a subnet's Name tag.
func (c *Cloud) RenameSubnet(id, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.subnets {
		if c.subnets[i].ID == id {
			c.subnets[i].Name = name
		}
	}
}

// AddSecurityGroup adds a security group.
func (c *Cloud) AddSecurityGroup(g SecurityGroup) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.groups = append(c.groups, g)
}

// AddEndpointService adds a service that covers these zones.
func (c *Cloud) AddEndpointService(name string, zones ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.services[name] = zones
}

// Network adds a small network to account: three "private" subnets in
// two zones, others, a security group, and the zone Z1 for zoneName.
func (c *Cloud) Network(account, zoneName string) {
	for _, s := range []Subnet{
		{"subnet-1", "prod-private-a", "vpc-1", "us-east-1a", account},
		{"subnet-2", "prod-private-a2", "vpc-1", "us-east-1a", account},
		{"subnet-3", "prod-Private-b", "vpc-1", "us-east-1b", account},
		{"subnet-4", "prod-public-a", "vpc-1", "us-east-1a", account},
		{"subnet-5", "private-shared", "vpc-9", "us-east-1c", "999999999999"},
	} {
		c.AddSubnet(s)
	}
	c.AddSecurityGroup(SecurityGroup{"sg-1", "endpoints", "vpc-1"})
	c.AddSecurityGroup(SecurityGroup{"sg-2", "endpoints", "vpc-2"})
	c.AddEndpointService("com.amazonaws.us-east-1.sqs", "us-east-1a", "us-east-1b")
	c.AddZone("Z1", account, zoneName)
}

func (c *Cloud) ec2(w http.ResponseWriter, form url.Values, account string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	action := form.Get("Action")
	fail := func(code string) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, "<Response><Errors><Error><Code>%s</Code><Message>refused in account %s</Message></Error></Errors><RequestID>r</RequestID></Response>", code, account)
	}
	if q := c.refuse[action]; len(q) > 0 {
		c.refuse[action] = q[1:]
		fail(q[0])
		return
	}
	var items strings.Builder
	set := ""
	switch action {
	case "DescribeSubnets":
		set = "subnetSet"
		for _, s := range c.subnets {
			if allows(form, "owner-id", s.Account) {
				fmt.Fprintf(&items, "<item><subnetId>%s</subnetId><vpcId>%s</vpcId><availabilityZone>%s</availabilityZone><ownerId>%s</ownerId><tagSet><item><key>Name</key><value>%s</value></item></tagSet></item>",
					s.ID, s.VPC, s.Zone, s.Account, escape(s.Name))
			}
		}
	case "DescribeSecurityGroups":
		set = "securityGroupInfo"
		for _, g := range c.groups {
			if allows(form, "vpc-id", g.VPC) && allows(form, "group-name", g.Name) {
				fmt.Fprintf(&items, "<item><groupId>%s</groupId><groupName>%s</groupName><vpcId>%s</vpcId></item>", g.ID, escape(g.Name), g.VPC)
			}
		}
	case "DescribeVpcEndpointServices":
		set = "serviceDetailSet"
		name := form.Get("ServiceName.1")
		zones, ok := c.services[name]
		if !ok {
			fail("InvalidServiceName")
			return
		}
		fmt.Fprintf(&items, "<item><serviceName>%s</serviceName><serviceType><item><serviceType>Interface</serviceType></item></serviceType><availabilityZoneSet>", name)
		for _, z := range zones {
			fmt.Fprintf(&items, "<item>%s</item>", z)
		}
		items.WriteString("</availabilityZoneSet></item>")
	}
	fmt.Fprintf(w, "<%sResponse><requestId>r</requestId><%s>%s</%s></%sResponse>", action, set, items.String(), set, action)
}

// allows reports whether the call's filter on name, if any, has the value.
func allows(form url.Values, name, value string) bool {
	for i := 1; form.Get(fmt.Sprintf("Filter.%d.Name", i)) != ""; i++ {
		if form.Get(fmt.Sprintf("Filter.%d.Name", i)) != name {
			continue
		}
		for j := 1; form.Has(fmt.Sprintf("Filter.%d.Value.%d", i, j)); j++ {
			if form.Get(fmt.Sprintf("Filter.%d.Value.%d", i, j)) == value {
				return true
			}
		}
		return false
	}
	return true
}

func escape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// endpoint checks an interface endpoint as AWS does and adds what AWS adds.
// It returns an error code.
func (c *Cloud) endpoint(id string, props map[string]any) string {
	if props["VpcEndpointType"] != "Interface" {
		return "InvalidRequest"
	}
	service, _ := props["ServiceName"].(string)
	covered, ok := c.services[service]
	if !ok {
		return "InvalidRequest"
	}
	raw, _ := json.Marshal(props)
	var want struct{ SubnetIds, SecurityGroupIds []string }
	_ = json.Unmarshal(raw, &want)
	var zones []string
	for _, n := range want.SubnetIds {
		at := slices.IndexFunc(c.subnets, func(s Subnet) bool { return s.ID == n })
		if at < 0 || c.subnets[at].VPC != props["VpcId"] || slices.Contains(zones, c.subnets[at].Zone) || !slices.Contains(covered, c.subnets[at].Zone) {
			return "InvalidRequest"
		}
		zones = append(zones, c.subnets[at].Zone)
	}
	for _, g := range want.SecurityGroupIds {
		if !slices.ContainsFunc(c.groups, func(x SecurityGroup) bool { return x.ID == g && x.VPC == props["VpcId"] }) {
			return "InvalidRequest"
		}
	}
	if len(zones) == 0 || len(want.SecurityGroupIds) == 0 {
		return "InvalidRequest"
	}
	// Names for one zone first: the order isn't promised for every service.
	entries := []any{}
	for _, z := range zones {
		entries = append(entries, "ZENDPOINTS:"+id+"-x1-"+z+".sqs.us-east-1.vpce.amazonaws.com")
	}
	props["DnsEntries"] = append(entries, "ZENDPOINTS:"+id+"-x1.sqs.us-east-1.vpce.amazonaws.com", "ZOTHER:sqs.us-east-1.amazonaws.com")
	props["Id"] = id
	return ""
}
