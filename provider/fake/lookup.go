package fake

import (
	"context"
	"strings"

	"github.com/ssg721/trellis/provider"
)

// Lookup pretends that whatever is asked for exists, so an intent type can be
// tried without a cloud. Plant a fault for the operation lookup to have
// something missing.
func (p *Provider) Lookup(ctx context.Context, req provider.Request) (provider.Result, error) {
	if err := p.fault(ctx, req, "lookup"); err != nil {
		return provider.Result{}, err
	}
	ids, out := []any{"fake-existing"}, map[string]any{}
	switch req.Type {
	case "AWS::EC2::Subnet":
		ids, out["VpcId"] = []any{"subnet-fake-a", "subnet-fake-b"}, "vpc-fake"
	case "AWS::EC2::SecurityGroup":
		ids = nil
		names, _ := req.Properties["names"].([]any)
		for _, n := range names {
			name, _ := n.(string)
			ids = append(ids, "sg-fake-"+name)
		}
	case "AWS::Route53::HostedZone":
		ids, out["Name"] = []any{"ZFAKE"}, req.Properties["name"]
	}
	out["Ids"] = ids
	if len(ids) == 1 {
		out["Id"] = ids[0]
	}
	text := make([]string, len(ids))
	for i, id := range ids {
		text[i], _ = id.(string)
	}
	return provider.Result{ExternalID: strings.Join(text, ","), Outputs: out}, nil
}
