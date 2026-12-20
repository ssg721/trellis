package ec2

import (
	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/internal/awserr"
)

var (
	errNoSubnets = &provider.Error{Class: provider.ActionRequired, Code: "SUBNETS_NOT_FOUND",
		Message: "no subnet in this account and region has that text in its name"}
	errManyVPCs = &provider.Error{Class: provider.Invalid, Code: "SUBNETS_IN_SEVERAL_VPCS",
		Message: "subnets in more than one VPC have that text in their name; use a text that fits only one VPC"}
	errNoZone = &provider.Error{Class: provider.ActionRequired, Code: "NO_COMMON_ZONE",
		Message: "none of the subnets is in an Availability Zone the endpoint service covers"}
	errNoService = &provider.Error{Class: provider.ActionRequired, Code: "ENDPOINT_SERVICE_NOT_FOUND",
		Message: "there is no such endpoint service in this region, or this account may not use it yet"}
	errNoGroup = &provider.Error{Class: provider.ActionRequired, Code: "SECURITY_GROUP_NOT_FOUND",
		Message: "a security group with one of those names doesn't exist in the subnets' VPC"}
)

// Codes are EC2's own error codes.
var Codes = awserr.Codes{
	"UnauthorizedOperation": {Class: provider.ActionRequired, Message: awserr.MissingPermission},
	"AuthFailure":           {Class: provider.ActionRequired, Message: awserr.ErrCredentials.Message},
	"RequestLimitExceeded":  {Class: provider.Transient, Message: awserr.SlowDown},
	"InvalidServiceName":    {Class: provider.ActionRequired, Message: errNoService.Message},
}
