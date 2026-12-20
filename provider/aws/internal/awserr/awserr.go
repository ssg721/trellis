// Package awserr says what an AWS error means for Trellis. Each service's
// package lists its own error codes; this one has what they share.
package awserr

import (
	"errors"
	"fmt"
	"strings"

	"github.com/aws/smithy-go"

	"github.com/ssg721/trellis/provider"
)

// Errors that more than one package finds itself.
var (
	ErrAlreadyExists = &provider.Error{Class: provider.ActionRequired, Code: "RESOURCE_ALREADY_EXISTS",
		Message: "a resource like this already exists and Trellis didn't make it; rename yours, or remove the other one"}
	ErrReplace = &provider.Error{Class: provider.Invalid, Code: "REPLACE_NOT_SUPPORTED",
		Message: "this setting can only be chosen when the resource is made"}
	ErrCredentials = &provider.Error{Class: provider.ActionRequired, Code: "AWS_CREDENTIALS",
		Message: "the AWS provider has no valid credentials"}
)

// Failed is an operation AWS ran and that failed.
type Failed struct {
	Code, Message string
	ID            string // the resource it was about, if AWS says so
}

func (e *Failed) Error() string { return e.Code + ": " + e.Message }

// Started is a lost answer about an operation AWS has started.
type Started struct{ Cause error }

func (e *Started) Error() string { return e.Cause.Error() }
func (e *Started) Unwrap() error { return e.Cause }

// Codes says what to do about each AWS error code, written without the
// "Exception" some end in.
type Codes map[string]Meaning

// Meaning is what an error code means for Trellis.
type Meaning struct {
	Class   provider.Class
	Message string
}

// Messages several codes share.
const (
	SlowDown          = "AWS asked to slow down; trying again"
	HadProblem        = "AWS had a problem; trying again"
	MissingPermission = "the AWS provider lacks a permission"
	RefusedSetting    = "AWS refused a setting of this resource"
)

// Common are the codes any AWS service may answer with.
var Common = Codes{
	"Throttling":           {provider.Transient, SlowDown},
	"InternalFailure":      {provider.Transient, HadProblem},
	"AccessDenied":         {provider.ActionRequired, MissingPermission},
	"ExpiredToken":         {provider.ActionRequired, ErrCredentials.Message},
	"UnrecognizedClient":   {provider.ActionRequired, ErrCredentials.Message},
	"InvalidClientTokenId": {provider.ActionRequired, ErrCredentials.Message},
	"Validation":           {provider.Invalid, RefusedSetting},
}

// Classifier decides what an error means.
type Classifier struct{ codes Codes }

// NewClassifier returns one that knows the codes of all tables. Two tables
// may not have the same code: which one counts would depend on their order.
func NewClassifier(tables ...Codes) *Classifier {
	all := Codes{}
	for _, t := range tables {
		for code, m := range t {
			if _, twice := all[code]; twice {
				panic(fmt.Sprintf("the AWS error code %s is listed twice", code))
			}
			all[code] = m
		}
	}
	return &Classifier{all}
}

// Classify decides what an error means for Trellis.
func (c *Classifier) Classify(err error) *provider.Error {
	var own *provider.Error
	if errors.As(err, &own) {
		copied := *own
		return &copied
	}
	var failed *Failed
	if errors.As(err, &failed) {
		return c.lookUp(failed.Code)
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		pe := c.lookUp(api.ErrorCode())
		// After a server error, or when only a question about a started
		// operation failed, that operation may still work out.
		var started *Started
		pe.Unsettled = api.ErrorFault() == smithy.FaultServer || errors.As(err, &started)
		return pe
	}
	return &provider.Error{Class: provider.Transient, Code: "AWS_UNREACHABLE", Message: "AWS didn't answer; trying again", Unsettled: true}
}

func (c *Classifier) lookUp(code string) *provider.Error {
	name := strings.TrimSuffix(code, "Exception")
	if known, ok := c.codes[name]; ok {
		return &provider.Error{Class: known.Class, Code: "AWS_" + screaming(name), Message: known.Message}
	}
	return &provider.Error{Class: provider.ActionRequired, Code: "AWS_ERROR", Message: "AWS refused the request"}
}

// Certain means the error is about the operation itself: AWS ran it and it
// failed, or would never accept it. Any other, such as missing credentials,
// says nothing about an operation an earlier call may have started.
func Certain(err error, pe *provider.Error) bool {
	var failed *Failed
	return errors.As(err, &failed) || errors.Is(err, ErrAlreadyExists) || pe.Class == provider.Invalid
}

// screaming turns AccessDenied into ACCESS_DENIED.
func screaming(name string) string {
	var b strings.Builder
	for i, r := range name {
		if i > 0 && r >= 'A' && r <= 'Z' {
			b.WriteByte('_')
		}
		b.WriteRune(r)
	}
	return strings.ToUpper(b.String())
}
