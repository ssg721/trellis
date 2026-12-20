// Package lookup is what every search for existing resources shares: how it
// reads what is asked, and how it answers.
package lookup

import (
	"errors"
	"strings"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/internal/props"
)

// ErrInvalid means a lookup asks in a way its type doesn't have.
var ErrInvalid = &provider.Error{Class: provider.Invalid, Code: "LOOKUP_INVALID",
	Message: "this intent type looks something up in a way the AWS provider doesn't understand"}

// Read reads what a lookup asks for. A misspelt key is an error, not a wider
// search.
func Read(req provider.Request, into any) error {
	if err := props.Into(req.Properties, into); err != nil {
		return errors.Join(ErrInvalid, err)
	}
	return nil
}

// Found gives what was found: Ids always, and Id when it is one.
func Found(ids []string, outputs map[string]any) provider.Result {
	outputs["Ids"] = List(ids)
	if len(ids) == 1 {
		outputs["Id"] = ids[0]
	}
	return provider.Result{ExternalID: strings.Join(ids, ","), Outputs: outputs}
}

// List is a list as an output.
func List(list []string) []any {
	out := make([]any, len(list))
	for i, s := range list {
		out[i] = s
	}
	return out
}
