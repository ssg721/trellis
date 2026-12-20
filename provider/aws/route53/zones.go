package route53

import (
	"context"
	"slices"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	sdk "github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/internal/lookup"
)

// Zones finds hosted zones.
type Zones struct{ dns *sdk.Client }

// NewZones returns a finder for one account.
func NewZones(cfg awssdk.Config) *Zones { return &Zones{dns: sdk.NewFromConfig(cfg)} }

// Find finds a zone by its exact name. If several have it, it is the private
// one that serves the VPC.
//
//	name, vpc
//	for_new_record   a record about to be made: stops if its name is taken,
//	                 before anything it would point at is made
func (z *Zones) Find(ctx context.Context, req provider.Request) (provider.Result, error) {
	var want struct {
		Name   string `json:"name"`
		VPC    string `json:"vpc"`
		Record string `json:"for_new_record"`
	}
	if err := lookup.Read(req, &want); err != nil {
		return provider.Result{}, err
	}
	name := plainName(want.Name)
	if name == "" {
		return provider.Result{}, lookup.ErrInvalid
	}
	var found []types.HostedZone
	in := &sdk.ListHostedZonesByNameInput{DNSName: &name}
	for more := true; more; {
		out, err := z.dns.ListHostedZonesByName(ctx, in)
		if err != nil {
			return provider.Result{}, err
		}
		more = out.IsTruncated
		for _, h := range out.HostedZones { // sorted, starting at the name
			if plainName(awssdk.ToString(h.Name)) != name {
				more = false
				break
			}
			found = append(found, h)
		}
		in.DNSName, in.HostedZoneId = out.NextDNSName, out.NextHostedZoneId
	}
	if len(found) > 1 {
		var serving []types.HostedZone
		for _, h := range found {
			if h.Config == nil || !h.Config.PrivateZone {
				continue
			}
			out, err := z.dns.GetHostedZone(ctx, &sdk.GetHostedZoneInput{Id: h.Id})
			if err != nil {
				return provider.Result{}, err
			}
			if slices.ContainsFunc(out.VPCs, func(v types.VPC) bool { return awssdk.ToString(v.VPCId) == want.VPC }) {
				serving = append(serving, h)
			}
		}
		if len(serving) != 1 {
			return provider.Result{}, errManyZones
		}
		found = serving
	}
	if len(found) == 0 {
		return provider.Result{}, errNoZone
	}
	id := strings.TrimPrefix(awssdk.ToString(found[0].Id), "/hostedzone/")
	if want.Record != "" && req.ExternalID == "" { // later, the record there is the one this was for
		taken, err := z.hasAddress(ctx, id, plainName(want.Record))
		if err != nil {
			return provider.Result{}, err
		}
		if taken {
			return provider.Result{}, errNameTaken
		}
	}
	return lookup.Found([]string{id}, map[string]any{"Name": name}), nil
}

// hasAddress reports whether a name has a record that says where it points.
func (z *Zones) hasAddress(ctx context.Context, zone, name string) (bool, error) {
	out, err := z.dns.ListResourceRecordSets(ctx, &sdk.ListResourceRecordSetsInput{HostedZoneId: &zone, StartRecordName: &name})
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(out.ResourceRecordSets, func(r types.ResourceRecordSet) bool {
		return plainName(awssdk.ToString(r.Name)) == name &&
			slices.Contains([]types.RRType{types.RRTypeA, types.RRTypeAaaa, types.RRTypeCname}, r.Type)
	}), nil
}
