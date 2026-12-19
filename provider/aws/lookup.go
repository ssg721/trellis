package aws

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	dnstypes "github.com/aws/aws-sdk-go-v2/service/route53/types"

	"github.com/ssg721/trellis/provider"
)

// lookups are the types that can be found by name. Cloud Control can't
// search, so each asks its own service. All of them only read.
var lookups = map[string]func(context.Context, *session, provider.Request) (provider.Result, error){
	"AWS::EC2::Subnet":         findSubnets,
	"AWS::EC2::SecurityGroup":  findSecurityGroups,
	"AWS::Route53::HostedZone": findHostedZone,
}

// Lookup finds what already exists.
func (p *Provider) Lookup(ctx context.Context, req provider.Request) (provider.Result, error) {
	find, ok := lookups[req.Type]
	if !ok {
		return provider.Result{}, p.explain(req, errNoLookup)
	}
	s, err := p.sessions.get(ctx, req.Target)
	if err != nil {
		return provider.Result{}, p.explain(req, err)
	}
	res, err := find(ctx, s, req)
	return res, p.explain(req, err)
}

// selector reads what a lookup asks for. A misspelt key is an error, not a
// wider search.
func selector(req provider.Request, into any) error {
	dec := json.NewDecoder(strings.NewReader(encode(req.Properties)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return errors.Join(errBadLookup, err)
	}
	return nil
}

// findSubnets finds an account's subnets whose Name tag contains a text,
// whatever its case. All must be in one VPC.
//
//	name_contains          such as private
//	one_per_zone           at most one per Availability Zone, as an endpoint needs
//	for_endpoint_service   only in zones this endpoint service covers
func findSubnets(ctx context.Context, s *session, req provider.Request) (provider.Result, error) {
	var want struct {
		Name       string `json:"name_contains"`
		OnePerZone bool   `json:"one_per_zone"`
		Service    string `json:"for_endpoint_service"`
	}
	if err := selector(req, &want); err != nil {
		return provider.Result{}, err
	}
	if want.Name == "" { // never "every subnet there is"
		return provider.Result{}, errBadLookup
	}

	var found []ec2types.Subnet
	pages := ec2.NewDescribeSubnetsPaginator(s.ec2, &ec2.DescribeSubnetsInput{Filters: []ec2types.Filter{
		{Name: awssdk.String("state"), Values: []string{"available"}},
		{Name: awssdk.String("owner-id"), Values: []string{s.account}}, // AWS allows no endpoints in subnets another account shares
	}})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return provider.Result{}, err
		}
		for _, n := range page.Subnets {
			if strings.Contains(strings.ToLower(nameTag(n.Tags)), strings.ToLower(want.Name)) {
				found = append(found, n)
			}
		}
	}
	if len(found) == 0 {
		return provider.Result{}, errNoSubnets
	}
	vpc := awssdk.ToString(found[0].VpcId)
	if slices.ContainsFunc(found, func(n ec2types.Subnet) bool { return awssdk.ToString(n.VpcId) != vpc }) {
		return provider.Result{}, errManyVPCs
	}

	if want.Service != "" {
		zones, err := serviceZones(ctx, s, want.Service)
		if err != nil {
			return provider.Result{}, err
		}
		found = slices.DeleteFunc(found, func(n ec2types.Subnet) bool { return !slices.Contains(zones, awssdk.ToString(n.AvailabilityZone)) })
		if len(found) == 0 {
			return provider.Result{}, errNoZone
		}
	}

	// By zone. Within one: what was chosen last time, so that a new subnet
	// doesn't move an endpoint that works; then by name.
	before := strings.Split(req.ExternalID, ",")
	slices.SortFunc(found, func(a, b ec2types.Subnet) int {
		return cmp.Or(
			strings.Compare(awssdk.ToString(a.AvailabilityZone), awssdk.ToString(b.AvailabilityZone)),
			-compareBool(slices.Contains(before, awssdk.ToString(a.SubnetId)), slices.Contains(before, awssdk.ToString(b.SubnetId))),
			strings.Compare(nameTag(a.Tags), nameTag(b.Tags)),
			strings.Compare(awssdk.ToString(a.SubnetId), awssdk.ToString(b.SubnetId)),
		)
	})
	if want.OnePerZone {
		found = slices.CompactFunc(found, func(a, b ec2types.Subnet) bool {
			return awssdk.ToString(a.AvailabilityZone) == awssdk.ToString(b.AvailabilityZone)
		})
	}
	var ids, names, zones []string
	for _, n := range found {
		ids = append(ids, awssdk.ToString(n.SubnetId))
		names = append(names, nameTag(n.Tags))
		zones = append(zones, awssdk.ToString(n.AvailabilityZone))
	}
	return foundResult(ids, map[string]any{"Names": anyList(names), "AvailabilityZones": anyList(zones), "VpcId": vpc}), nil
}

// serviceZones lists the zones where this account can reach a service.
func serviceZones(ctx context.Context, s *session, service string) ([]string, error) {
	out, err := s.ec2.DescribeVpcEndpointServices(ctx, &ec2.DescribeVpcEndpointServicesInput{ServiceNames: []string{service}})
	if err != nil {
		return nil, err
	}
	var zones []string
	for _, d := range out.ServiceDetails {
		if slices.ContainsFunc(d.ServiceType, func(t ec2types.ServiceTypeDetail) bool { return t.ServiceType == ec2types.ServiceTypeInterface }) {
			zones = append(zones, d.AvailabilityZones...)
		}
	}
	if len(zones) == 0 {
		return nil, errNoService
	}
	return zones, nil
}

// findSecurityGroups finds groups by their exact names in one VPC. All of
// them must exist: leaving one out would leave traffic blocked, or open.
//
//	names, vpc
func findSecurityGroups(ctx context.Context, s *session, req provider.Request) (provider.Result, error) {
	var want struct {
		Names []string `json:"names"`
		VPC   string   `json:"vpc"`
	}
	if err := selector(req, &want); err != nil {
		return provider.Result{}, err
	}
	if len(want.Names) == 0 || want.VPC == "" {
		return provider.Result{}, errBadLookup
	}
	byName := map[string]string{}
	pages := ec2.NewDescribeSecurityGroupsPaginator(s.ec2, &ec2.DescribeSecurityGroupsInput{Filters: []ec2types.Filter{
		{Name: awssdk.String("vpc-id"), Values: []string{want.VPC}},
		{Name: awssdk.String("group-name"), Values: want.Names},
	}})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return provider.Result{}, err
		}
		for _, g := range page.SecurityGroups {
			byName[awssdk.ToString(g.GroupName)] = awssdk.ToString(g.GroupId)
		}
	}
	var ids []string
	for _, name := range want.Names {
		id, ok := byName[name] // exact: AWS's filter reads * and ? as wildcards
		if !ok {
			return provider.Result{}, errNoGroup
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return foundResult(slices.Compact(ids), map[string]any{"VpcId": want.VPC}), nil
}

// findHostedZone finds a zone by its exact name. If several have it, it is
// the private one that serves the VPC.
//
//	name, vpc
//	for_new_record   a record about to be made: stops if its name is taken,
//	                 before anything it would point at is made
func findHostedZone(ctx context.Context, s *session, req provider.Request) (provider.Result, error) {
	var want struct {
		Name   string `json:"name"`
		VPC    string `json:"vpc"`
		Record string `json:"for_new_record"`
	}
	if err := selector(req, &want); err != nil {
		return provider.Result{}, err
	}
	name := plainName(want.Name)
	if name == "" {
		return provider.Result{}, errBadLookup
	}
	var found []dnstypes.HostedZone
	in := &route53.ListHostedZonesByNameInput{DNSName: &name}
	for more := true; more; {
		out, err := s.dns.ListHostedZonesByName(ctx, in)
		if err != nil {
			return provider.Result{}, err
		}
		more = out.IsTruncated
		for _, z := range out.HostedZones { // sorted, starting at the name
			if plainName(awssdk.ToString(z.Name)) != name {
				more = false
				break
			}
			found = append(found, z)
		}
		in.DNSName, in.HostedZoneId = out.NextDNSName, out.NextHostedZoneId
	}
	if len(found) > 1 {
		var serving []dnstypes.HostedZone
		for _, z := range found {
			if z.Config == nil || !z.Config.PrivateZone {
				continue
			}
			out, err := s.dns.GetHostedZone(ctx, &route53.GetHostedZoneInput{Id: z.Id})
			if err != nil {
				return provider.Result{}, err
			}
			if slices.ContainsFunc(out.VPCs, func(v dnstypes.VPC) bool { return awssdk.ToString(v.VPCId) == want.VPC }) {
				serving = append(serving, z)
			}
		}
		if len(serving) != 1 {
			return provider.Result{}, errManyZones
		}
		found = serving
	}
	if len(found) == 0 {
		return provider.Result{}, errNoHostedZone
	}
	id := strings.TrimPrefix(awssdk.ToString(found[0].Id), "/hostedzone/")
	if want.Record != "" && req.ExternalID == "" { // later, the record there is the one this was for
		taken, err := hasAddress(ctx, s, id, plainName(want.Record))
		if err != nil {
			return provider.Result{}, err
		}
		if taken {
			return provider.Result{}, errNameTaken
		}
	}
	return foundResult([]string{id}, map[string]any{"Name": name}), nil
}

// hasAddress reports whether a name has a record that says where it points.
func hasAddress(ctx context.Context, s *session, zone, name string) (bool, error) {
	out, err := s.dns.ListResourceRecordSets(ctx, &route53.ListResourceRecordSetsInput{HostedZoneId: &zone, StartRecordName: &name})
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(out.ResourceRecordSets, func(r dnstypes.ResourceRecordSet) bool {
		return plainName(awssdk.ToString(r.Name)) == name &&
			slices.Contains([]dnstypes.RRType{dnstypes.RRTypeA, dnstypes.RRTypeAaaa, dnstypes.RRTypeCname}, r.Type)
	}), nil
}

// foundResult gives what was found: Ids always, and Id when it is one.
func foundResult(ids []string, outputs map[string]any) provider.Result {
	outputs["Ids"] = anyList(ids)
	if len(ids) == 1 {
		outputs["Id"] = ids[0]
	}
	return provider.Result{ExternalID: strings.Join(ids, ","), Outputs: outputs}
}

func nameTag(tags []ec2types.Tag) string {
	for _, t := range tags {
		if awssdk.ToString(t.Key) == "Name" {
			return awssdk.ToString(t.Value)
		}
	}
	return ""
}

func anyList(list []string) []any {
	out := make([]any, len(list))
	for i, s := range list {
		out[i] = s
	}
	return out
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}
