package aws

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// session is AWS in one account and region.
type session struct {
	cloud *cloudcontrol.Client
	types *cloudformation.Client
	dns   *route53.Client
	ec2   *ec2.Client

	account string
}

// sessions keeps one session per account and region.
type sessions struct {
	role string
	mu   sync.Mutex
	open map[string]*session
}

func newSessions(opts Options) *sessions {
	return &sessions{role: opts.RoleARN, open: map[string]*session{}}
}

// get returns the session for a target. A new one first checks that the
// credentials are for the target's account, so a wrong profile can't make
// resources in the wrong place.
func (s *sessions) get(ctx context.Context, target map[string]any) (*session, error) {
	account, _ := target["account"].(string)
	region, _ := target["region"].(string)
	if account == "" || region == "" {
		return nil, errTarget
	}
	if region == "global" {
		region = "us-east-1" // where AWS serves its global resources
	}
	key := account + "/" + region
	s.mu.Lock()
	open := s.open[key]
	s.mu.Unlock()
	if open != nil {
		return open, nil
	}

	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, errors.Join(errCredentials, err)
	}
	if s.role != "" {
		arn := strings.ReplaceAll(s.role, "{account}", account)
		cfg.Credentials = awssdk.NewCredentialsCache(stscreds.NewAssumeRoleProvider(sts.NewFromConfig(cfg), arn))
	}
	if _, err := cfg.Credentials.Retrieve(ctx); err != nil {
		return nil, errors.Join(errCredentials, err)
	}
	me, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return nil, err
	}
	if got := awssdk.ToString(me.Account); got != account {
		return nil, errors.Join(errWrongAccount, fmt.Errorf("signed in to %s, want %s", got, account))
	}
	open = &session{cloud: cloudcontrol.NewFromConfig(cfg), types: cloudformation.NewFromConfig(cfg), dns: route53.NewFromConfig(cfg),
		ec2: ec2.NewFromConfig(cfg), account: account}
	s.mu.Lock()
	s.open[key] = open
	s.mu.Unlock()
	return open, nil
}
