package cloudcontrol

import (
	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/internal/awserr"
)

var errNotOurs = &provider.Error{Class: provider.ActionRequired, Code: "RESOURCE_NOT_OURS",
	Message: "the resource no longer has its trellis:node_id tag, so Trellis won't touch it; put the tag back, or delete the resource"}

// Codes are Cloud Control's own error codes, and CloudFormation's about
// resource types. Failed operations and refused calls use nearly the same
// names.
var Codes = awserr.Codes{
	"ServiceInternalError":         {Class: provider.Transient, Message: awserr.HadProblem},
	"HandlerInternalFailure":       {Class: provider.Transient, Message: awserr.HadProblem},
	"HandlerFailure":               {Class: provider.Transient, Message: awserr.HadProblem},
	"NetworkFailure":               {Class: provider.Transient, Message: awserr.HadProblem},
	"ServiceTimeout":               {Class: provider.Transient, Message: "AWS took too long; trying again"},
	"ResourceConflict":             {Class: provider.Transient, Message: "the resource is busy; trying again"},
	"ConcurrentOperation":          {Class: provider.Transient, Message: "the resource is busy; trying again"},
	"NotStabilized":                {Class: provider.ActionRequired, Message: "AWS made the resource, but it didn't become ready"},
	"UnauthorizedTaggingOperation": {Class: provider.ActionRequired, Message: "the AWS provider lacks the permission to tag this resource"},
	"InvalidCredentials":           {Class: provider.ActionRequired, Message: awserr.ErrCredentials.Message},
	"ServiceLimitExceeded":         {Class: provider.ActionRequired, Message: "an AWS quota is used up"},
	"AlreadyExists":                {Class: provider.ActionRequired, Message: awserr.ErrAlreadyExists.Message},
	"ClientTokenConflict":          {Class: provider.ActionRequired, Message: "an earlier create with other settings may still be running in AWS"},
	"GeneralService":               {Class: provider.ActionRequired, Message: "AWS refused the request"},
	"InvalidRequest":               {Class: provider.Invalid, Message: awserr.RefusedSetting},
	"NotUpdatable":                 {Class: provider.Invalid, Message: awserr.ErrReplace.Message},
	"TypeNotFound":                 {Class: provider.Invalid, Message: "AWS doesn't know this resource type"},
	"UnsupportedAction":            {Class: provider.Invalid, Message: "AWS Cloud Control doesn't support this resource type"},
}
