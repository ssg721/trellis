package ec2

import (
	"context"
	"slices"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	sdk "github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/internal/lookup"
)

// SecurityGroups finds security groups.
type SecurityGroups struct{ ec2 *sdk.Client }

// NewSecurityGroups returns a finder for one account and region.
func NewSecurityGroups(cfg awssdk.Config) *SecurityGroups {
	return &SecurityGroups{ec2: sdk.NewFromConfig(cfg)}
}

// Find finds groups by their exact names in one VPC. All of them must exist:
// leaving one out would leave traffic blocked, or open.
//
//	names, vpc
func (s *SecurityGroups) Find(ctx context.Context, req provider.Request) (provider.Result, error) {
	var want struct {
		Names []string `json:"names"`
		VPC   string   `json:"vpc"`
	}
	if err := lookup.Read(req, &want); err != nil {
		return provider.Result{}, err
	}
	if len(want.Names) == 0 || want.VPC == "" {
		return provider.Result{}, lookup.ErrInvalid
	}
	byName := map[string]string{}
	pages := sdk.NewDescribeSecurityGroupsPaginator(s.ec2, &sdk.DescribeSecurityGroupsInput{Filters: []types.Filter{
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
	return lookup.Found(slices.Compact(ids), map[string]any{"VpcId": want.VPC}), nil
}
