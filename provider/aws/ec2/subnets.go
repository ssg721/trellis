package ec2

import (
	"cmp"
	"context"
	"slices"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	sdk "github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/internal/lookup"
)

// Subnets finds subnets.
type Subnets struct {
	ec2     *sdk.Client
	account string
}

// NewSubnets returns a finder for one account and region.
func NewSubnets(cfg awssdk.Config, account string) *Subnets {
	return &Subnets{ec2: sdk.NewFromConfig(cfg), account: account}
}

// Find finds the account's subnets whose Name tag contains a text,
// whatever its case. All must be in one VPC.
//
//	name_contains          such as private
//	one_per_zone           at most one per Availability Zone, as an endpoint needs
//	for_endpoint_service   only in zones this endpoint service covers
func (s *Subnets) Find(ctx context.Context, req provider.Request) (provider.Result, error) {
	var want struct {
		Name       string `json:"name_contains"`
		OnePerZone bool   `json:"one_per_zone"`
		Service    string `json:"for_endpoint_service"`
	}
	if err := lookup.Read(req, &want); err != nil {
		return provider.Result{}, err
	}
	if want.Name == "" { // never "every subnet there is"
		return provider.Result{}, lookup.ErrInvalid
	}

	var found []types.Subnet
	pages := sdk.NewDescribeSubnetsPaginator(s.ec2, &sdk.DescribeSubnetsInput{Filters: []types.Filter{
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
	if slices.ContainsFunc(found, func(n types.Subnet) bool { return awssdk.ToString(n.VpcId) != vpc }) {
		return provider.Result{}, errManyVPCs
	}

	if want.Service != "" {
		zones, err := s.serviceZones(ctx, want.Service)
		if err != nil {
			return provider.Result{}, err
		}
		found = slices.DeleteFunc(found, func(n types.Subnet) bool { return !slices.Contains(zones, awssdk.ToString(n.AvailabilityZone)) })
		if len(found) == 0 {
			return provider.Result{}, errNoZone
		}
	}

	// By zone. Within one: what was chosen last time, so that a new subnet
	// doesn't move an endpoint that works; then by name.
	before := strings.Split(req.ExternalID, ",")
	slices.SortFunc(found, func(a, b types.Subnet) int {
		return cmp.Or(
			strings.Compare(awssdk.ToString(a.AvailabilityZone), awssdk.ToString(b.AvailabilityZone)),
			-compareBool(slices.Contains(before, awssdk.ToString(a.SubnetId)), slices.Contains(before, awssdk.ToString(b.SubnetId))),
			strings.Compare(nameTag(a.Tags), nameTag(b.Tags)),
			strings.Compare(awssdk.ToString(a.SubnetId), awssdk.ToString(b.SubnetId)),
		)
	})
	if want.OnePerZone {
		found = slices.CompactFunc(found, func(a, b types.Subnet) bool {
			return awssdk.ToString(a.AvailabilityZone) == awssdk.ToString(b.AvailabilityZone)
		})
	}
	var ids, names, zones []string
	for _, n := range found {
		ids = append(ids, awssdk.ToString(n.SubnetId))
		names = append(names, nameTag(n.Tags))
		zones = append(zones, awssdk.ToString(n.AvailabilityZone))
	}
	return lookup.Found(ids, map[string]any{"Names": lookup.List(names), "AvailabilityZones": lookup.List(zones), "VpcId": vpc}), nil
}

// serviceZones lists the zones where this account can reach a service.
func (s *Subnets) serviceZones(ctx context.Context, service string) ([]string, error) {
	out, err := s.ec2.DescribeVpcEndpointServices(ctx, &sdk.DescribeVpcEndpointServicesInput{ServiceNames: []string{service}})
	if err != nil {
		return nil, err
	}
	var zones []string
	for _, d := range out.ServiceDetails {
		if slices.ContainsFunc(d.ServiceType, func(t types.ServiceTypeDetail) bool { return t.ServiceType == types.ServiceTypeInterface }) {
			zones = append(zones, d.AvailabilityZones...)
		}
	}
	if len(zones) == 0 {
		return nil, errNoService
	}
	return zones, nil
}

func nameTag(tags []types.Tag) string {
	for _, t := range tags {
		if awssdk.ToString(t.Key) == "Name" {
			return awssdk.ToString(t.Value)
		}
	}
	return ""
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
