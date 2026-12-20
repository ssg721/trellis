package aws

import "github.com/ssg721/trellis/provider"

var (
	errTarget = &provider.Error{Class: provider.Invalid, Code: "AWS_TARGET_INCOMPLETE",
		Message: "the placement must give an AWS account and a region"}
	errWrongAccount = &provider.Error{Class: provider.ActionRequired, Code: "AWS_WRONG_ACCOUNT",
		Message: "the AWS provider is signed in to another account than the one this belongs in"}
	errNoLookup = &provider.Error{Class: provider.Invalid, Code: "LOOKUP_NOT_SUPPORTED",
		Message: "this intent type looks up something the AWS provider can't search for"}
)
