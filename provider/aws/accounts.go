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
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/ssg721/trellis/provider/aws/cloudcontrol"
	"github.com/ssg721/trellis/provider/aws/internal/awserr"
)

// accounts is where the provider is signed in: the services of each account
// and region it has worked in.
type accounts struct {
	role    string
	schemas *cloudcontrol.Schemas
	mu      sync.Mutex
	open    map[string]*services
}

func newAccounts(opts Options) *accounts {
	return &accounts{role: opts.RoleARN, schemas: cloudcontrol.NewSchemas(), open: map[string]*services{}}
}

// get returns the services at a target. The first time, it checks that the
// credentials are for the target's account, so a wrong profile can't make
// resources in the wrong place.
func (a *accounts) get(ctx context.Context, target map[string]any) (*services, error) {
	account, _ := target["account"].(string)
	region, _ := target["region"].(string)
	if account == "" || region == "" {
		return nil, errTarget
	}
	if region == "global" {
		region = "us-east-1" // where AWS serves its global resources
	}
	key := account + "/" + region
	a.mu.Lock()
	open := a.open[key]
	a.mu.Unlock()
	if open != nil {
		return open, nil
	}

	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, errors.Join(awserr.ErrCredentials, err)
	}
	if a.role != "" {
		arn := strings.ReplaceAll(a.role, "{account}", account)
		cfg.Credentials = awssdk.NewCredentialsCache(stscreds.NewAssumeRoleProvider(sts.NewFromConfig(cfg), arn))
	}
	if _, err := cfg.Credentials.Retrieve(ctx); err != nil {
		return nil, errors.Join(awserr.ErrCredentials, err)
	}
	me, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return nil, err
	}
	if got := awssdk.ToString(me.Account); got != account {
		return nil, errors.Join(errWrongAccount, fmt.Errorf("signed in to %s, want %s", got, account))
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if open = a.open[key]; open == nil { // another call may have been quicker
		open = connect(cfg, account, a.schemas)
		a.open[key] = open
	}
	return open, nil
}
