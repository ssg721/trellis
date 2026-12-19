package aws

import (
	"errors"

	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"
	"github.com/aws/smithy-go"

	"github.com/ssg721/trellis/provider"
)

// Errors this provider finds itself.
var (
	errAlreadyExists = &provider.Error{Class: provider.ActionRequired, Code: "RESOURCE_ALREADY_EXISTS",
		Message: "a resource like this already exists and Trellis didn't make it; rename yours, or remove the other one"}
	errNotOurs = &provider.Error{Class: provider.ActionRequired, Code: "RESOURCE_NOT_OURS",
		Message: "the resource no longer has its trellis:node_id tag, so Trellis won't touch it; put the tag back, or delete the resource"}
	errReplace = &provider.Error{Class: provider.Invalid, Code: "REPLACE_NOT_SUPPORTED",
		Message: "this setting can only be chosen when the resource is made"}
	errTarget = &provider.Error{Class: provider.Invalid, Code: "AWS_TARGET_INCOMPLETE",
		Message: "the placement must give an AWS account and a region"}
	errWrongAccount = &provider.Error{Class: provider.ActionRequired, Code: "AWS_WRONG_ACCOUNT",
		Message: "the AWS provider is signed in to another account than the one this belongs in"}
	errDNSRecord = &provider.Error{Class: provider.Invalid, Code: "DNS_RECORD_INVALID",
		Message: "the DNS record needs HostedZoneId, Name and Type, and only settings Route 53 knows"}
	errChanged = &provider.Error{Class: provider.Transient, Code: "RESOURCE_CHANGED",
		Message: "the resource changed at the same moment; trying again"}
	errNoLookup = &provider.Error{Class: provider.Invalid, Code: "LOOKUP_NOT_SUPPORTED",
		Message: "this intent type looks up something the AWS provider can't search for"}
	errBadLookup = &provider.Error{Class: provider.Invalid, Code: "LOOKUP_INVALID",
		Message: "this intent type looks something up in a way the AWS provider doesn't understand"}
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
	errNoHostedZone = &provider.Error{Class: provider.ActionRequired, Code: "HOSTED_ZONE_NOT_FOUND",
		Message: "this account has no hosted zone with that name"}
	errNameTaken = &provider.Error{Class: provider.ActionRequired, Code: "DNS_NAME_TAKEN",
		Message: "the hosted zone already has a record with that name; choose another, or remove the old one"}
	errManyZones = &provider.Error{Class: provider.ActionRequired, Code: "HOSTED_ZONE_AMBIGUOUS",
		Message: "several hosted zones have that name, and not exactly one is a private zone of the subnets' VPC"}
	errCredentials = &provider.Error{Class: provider.ActionRequired, Code: "AWS_CREDENTIALS",
		Message: "the AWS provider has no valid credentials"}
)

// failedError is an operation AWS ran and that failed.
type failedError struct{ code, message, id string }

func (e *failedError) Error() string { return e.code + ": " + e.message }

// startedError is a lost answer about an operation AWS has started.
type startedError struct{ cause error }

func (e *startedError) Error() string { return e.cause.Error() }
func (e *startedError) Unwrap() error { return e.cause }

// codes says what to do about each AWS error code. Failed operations and
// refused calls use nearly the same names; calls end in "Exception".
var codes = map[string]struct {
	class   provider.Class
	message string
}{
	"Throttling":                   {provider.Transient, "AWS asked to slow down; trying again"},
	"ServiceInternalError":         {provider.Transient, "AWS had a problem; trying again"},
	"InternalFailure":              {provider.Transient, "AWS had a problem; trying again"},
	"HandlerInternalFailure":       {provider.Transient, "AWS had a problem; trying again"},
	"HandlerFailure":               {provider.Transient, "AWS had a problem; trying again"},
	"NetworkFailure":               {provider.Transient, "AWS had a problem; trying again"},
	"ServiceTimeout":               {provider.Transient, "AWS took too long; trying again"},
	"ResourceConflict":             {provider.Transient, "the resource is busy; trying again"},
	"ConcurrentOperation":          {provider.Transient, "the resource is busy; trying again"},
	"NotStabilized":                {provider.ActionRequired, "AWS made the resource, but it didn't become ready"},
	"AccessDenied":                 {provider.ActionRequired, "the AWS provider lacks a permission"},
	"UnauthorizedTaggingOperation": {provider.ActionRequired, "the AWS provider lacks the permission to tag this resource"},
	"InvalidCredentials":           {provider.ActionRequired, errCredentials.Message},
	"ExpiredToken":                 {provider.ActionRequired, errCredentials.Message},
	"UnrecognizedClient":           {provider.ActionRequired, errCredentials.Message},
	"InvalidClientTokenId":         {provider.ActionRequired, errCredentials.Message},
	"ServiceLimitExceeded":         {provider.ActionRequired, "an AWS quota is used up"},
	"AlreadyExists":                {provider.ActionRequired, errAlreadyExists.Message},
	"ClientTokenConflict":          {provider.ActionRequired, "an earlier create with other settings may still be running in AWS"},
	"GeneralService":               {provider.ActionRequired, "AWS refused the request"},
	"InvalidRequest":               {provider.Invalid, "AWS refused a setting of this resource"},
	"Validation":                   {provider.Invalid, "AWS refused a setting of this resource"},
	"NotUpdatable":                 {provider.Invalid, errReplace.Message},
	"UnauthorizedOperation":        {provider.ActionRequired, "the AWS provider lacks a permission"},
	"AuthFailure":                  {provider.ActionRequired, errCredentials.Message},
	"RequestLimitExceeded":         {provider.Transient, "AWS asked to slow down; trying again"},
	"InvalidServiceName":           {provider.ActionRequired, errNoService.Message},
	"InvalidChangeBatch":           {provider.Invalid, "Route 53 refused the DNS record"},
	"InvalidInput":                 {provider.Invalid, "Route 53 refused a setting of the DNS record"},
	"NoSuchHealthCheck":            {provider.Invalid, "the DNS record names a health check that doesn't exist"},
	"NoSuchHostedZone":             {provider.ActionRequired, "the hosted zone doesn't exist in this account"},
	"PriorRequestNotComplete":      {provider.Transient, "Route 53 is busy with this zone; trying again"},
	"TypeNotFound":                 {provider.Invalid, "AWS doesn't know this resource type"},
	"UnsupportedAction":            {provider.Invalid, "AWS Cloud Control doesn't support this resource type"},
}

// classify decides what an error means for Trellis.
func classify(err error) *provider.Error {
	var own *provider.Error
	if errors.As(err, &own) {
		copied := *own
		return &copied
	}
	var failed *failedError
	if errors.As(err, &failed) {
		return lookUp(failed.code)
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		pe := lookUp(api.ErrorCode())
		// After a server error, or when only a question about a started
		// operation failed, that operation may still work out.
		var started *startedError
		pe.Unsettled = api.ErrorFault() == smithy.FaultServer || errors.As(err, &started)
		return pe
	}
	return &provider.Error{Class: provider.Transient, Code: "AWS_UNREACHABLE", Message: "AWS didn't answer; trying again", Unsettled: true}
}

// certain means the error is about the operation itself: AWS ran it and it
// failed, or would never accept it. Any other, such as missing credentials,
// says nothing about an operation an earlier call may have started.
func certain(err error, pe *provider.Error) bool {
	var failed *failedError
	return errors.As(err, &failed) || errors.Is(err, errAlreadyExists) || pe.Class == provider.Invalid
}

func lookUp(code string) *provider.Error {
	name := trimException(code)
	if known, ok := codes[name]; ok {
		return &provider.Error{Class: known.class, Code: "AWS_" + screaming(name), Message: known.message}
	}
	return &provider.Error{Class: provider.ActionRequired, Code: "AWS_ERROR", Message: "AWS refused the request"}
}

// busy means another operation on the same resource is still going on:
// usually our own, from an earlier call.
func busy(err error) bool {
	var running *types.ConcurrentOperationException
	return errors.As(err, &running)
}
