package aws

import (
	"context"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/cloudcontrol"
	"github.com/ssg721/trellis/provider/aws/ec2"
	"github.com/ssg721/trellis/provider/aws/internal/awserr"
	"github.com/ssg721/trellis/provider/aws/route53"
)

// handler makes, changes, reads and deletes resources. Except for Create, the
// request has the resource's ExternalID. An error is AWS's own, or one
// already classified.
type handler interface {
	Create(ctx context.Context, req provider.Request) (provider.Result, error)
	Update(ctx context.Context, req provider.Request) (provider.Result, error)
	Read(ctx context.Context, req provider.Request) (provider.Result, error)
	Delete(ctx context.Context, req provider.Request) (provider.Result, error)
}

// finder finds resources that already exist. It never changes anything.
type finder interface {
	Find(ctx context.Context, req provider.Request) (provider.Result, error)
}

// services are the AWS services in one account and region.
type services struct {
	handlers map[string]handler // the types that don't go through Cloud Control
	others   handler            // every other type
	finders  map[string]finder  // the types that can be looked up
}

// connect is the one place that says which package does which type.
func connect(cfg awssdk.Config, account string, schemas *cloudcontrol.Schemas) *services {
	return &services{
		handlers: map[string]handler{
			route53.RecordSet: route53.NewRecords(cfg),
		},
		others: cloudcontrol.New(cfg, schemas, map[string]cloudcontrol.MoreOutputs{
			ec2.VPCEndpoint: ec2.AddEndpointName,
		}),
		finders: map[string]finder{
			ec2.Subnet:         ec2.NewSubnets(cfg, account),
			ec2.SecurityGroup:  ec2.NewSecurityGroups(cfg),
			route53.HostedZone: route53.NewZones(cfg),
		},
	}
}

// newClassifier knows the error codes of every service above.
func newClassifier() *awserr.Classifier {
	return awserr.NewClassifier(awserr.Common, cloudcontrol.Codes, ec2.Codes, route53.Codes)
}

func (s *services) handler(typ string) handler {
	if own, ok := s.handlers[typ]; ok {
		return own
	}
	return s.others
}

func (s *services) finder(typ string) (finder, error) {
	if f, ok := s.finders[typ]; ok {
		return f, nil
	}
	return nil, errNoLookup
}
