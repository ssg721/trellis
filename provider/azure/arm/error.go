package arm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
)

// ErrCredentials means the client couldn't sign in.
var ErrCredentials = errors.New("no valid Azure credentials")

// Error is ARM saying no.
type Error struct {
	Status int      // the HTTP status; 0 for a deployment that failed
	Codes  []string // the most exact first: ARM wraps the real reason in general ones
	Text   string   // ARM's own words, which can name the resource
}

func (e *Error) Error() string {
	return fmt.Sprintf("ARM: %d %s: %s", e.Status, strings.Join(e.Codes, " in "), e.Text)
}

// Has reports whether any of the codes is one of these.
func (e *Error) Has(codes ...string) bool {
	return slices.ContainsFunc(e.Codes, func(c string) bool { return slices.Contains(codes, c) })
}

// IsGone reports whether err says for certain that a resource doesn't exist.
// ARM also answers 404 for a subscription the credentials can't see: then
// the resource may well be there.
func IsGone(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound && len(e.Codes) > 0 &&
		!e.Has("SubscriptionNotFound", "InvalidSubscriptionId", "InvalidResourceType", "InvalidResourceNamespace")
}

// IsFailed reports whether err is about a deployment that ARM ran and that
// didn't work. Any other error says nothing about the deployment.
func IsFailed(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == 0
}

// refused turns the SDK's error for an answer into an *Error. Any other
// error, such as no answer at all, stays as it is.
func refused(err error) error {
	var answer *azcore.ResponseError
	if !errors.As(err, &answer) {
		return err
	}
	e := &Error{Status: answer.StatusCode}
	if answer.RawResponse != nil {
		if body, err := runtime.Payload(answer.RawResponse); err == nil {
			e.Text = string(body)
			e.Codes = codes(body)
		}
	}
	if len(e.Codes) == 0 && answer.ErrorCode != "" {
		e.Codes = []string{answer.ErrorCode}
	}
	return e
}

// failed is a deployment that ARM ran and that didn't work.
func failed(state string, reason json.RawMessage) *Error {
	return &Error{Codes: append(codes(reason), state), Text: string(reason)}
}

// codes lists every code in an ARM error, the innermost first. Reasons are
// nested in details, or as JSON inside a message.
func codes(raw []byte) []string {
	var e struct {
		Error   json.RawMessage
		Code    string
		Message string
		Details []json.RawMessage
	}
	if json.Unmarshal(raw, &e) != nil {
		return nil
	}
	var out []string
	for _, d := range e.Details {
		out = append(out, codes(d)...)
	}
	out = append(out, codes([]byte(e.Message))...)
	out = append(out, codes(e.Error)...)
	if e.Code != "" {
		out = append(out, e.Code)
	}
	return out
}
