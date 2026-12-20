package route53

import (
	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/internal/awserr"
)

var (
	errRecord = &provider.Error{Class: provider.Invalid, Code: "DNS_RECORD_INVALID",
		Message: "the DNS record needs HostedZoneId, Name and Type, and only settings Route 53 knows"}
	errChanged = &provider.Error{Class: provider.Transient, Code: "RESOURCE_CHANGED",
		Message: "the resource changed at the same moment; trying again"}
	errNameTaken = &provider.Error{Class: provider.ActionRequired, Code: "DNS_NAME_TAKEN",
		Message: "the hosted zone already has a record with that name; choose another, or remove the old one"}
	errNoZone = &provider.Error{Class: provider.ActionRequired, Code: "HOSTED_ZONE_NOT_FOUND",
		Message: "this account has no hosted zone with that name"}
	errManyZones = &provider.Error{Class: provider.ActionRequired, Code: "HOSTED_ZONE_AMBIGUOUS",
		Message: "several hosted zones have that name, and not exactly one is a private zone of the subnets' VPC"}
)

// Codes are Route 53's own error codes.
var Codes = awserr.Codes{
	"InvalidChangeBatch":      {Class: provider.Invalid, Message: "Route 53 refused the DNS record"},
	"InvalidInput":            {Class: provider.Invalid, Message: "Route 53 refused a setting of the DNS record"},
	"NoSuchHealthCheck":       {Class: provider.Invalid, Message: "the DNS record names a health check that doesn't exist"},
	"NoSuchHostedZone":        {Class: provider.ActionRequired, Message: "the hosted zone doesn't exist in this account"},
	"PriorRequestNotComplete": {Class: provider.Transient, Message: "Route 53 is busy with this zone; trying again"},
}
