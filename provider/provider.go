// Package provider is the contract between Trellis and a cloud: everything a
// provider is told, and everything it answers.
//
// Providers stand apart from the engine. They import nothing else of
// Trellis, so one can be built, tested and run on its own: inside the
// reconciler, or beside it as its own program (package httpapi). A provider
// sees one resource at a time, never teams, intents or templates.
package provider

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// Provider manages the resources of one cloud.
//
// Every call is safe to repeat: the same request twice never makes two
// resources. Calls answer quickly. Work that takes minutes is started and
// answered with InProgress; the same request then comes again, with the same
// Token, until it is done.
type Provider interface {
	// Apply creates or updates the resource. An update of one that no longer
	// exists answers ErrNotFound. An error with an ExternalID means the
	// resource was made but isn't right yet: the next call is an update.
	Apply(ctx context.Context, req Request) (Result, error)
	// Read returns the resource's current outputs, or ErrNotFound. It never
	// changes anything, and never answers InProgress.
	Read(ctx context.Context, req Request) (Result, error)
	// Delete removes the resource. Deleting what is already gone succeeds.
	Delete(ctx context.Context, req Request) (Result, error)
	// Lookup finds resources that already exist, by what Properties ask
	// for, such as a name. It never changes anything, and never answers
	// InProgress. ExternalID is what it answered last time, if anything, so
	// it can keep its choice. Finding nothing is an ActionRequired error:
	// somebody may still make it.
	Lookup(ctx context.Context, req Request) (Result, error)
}

// Operations a provider is asked to do.
const (
	OpCreate = "create"
	OpUpdate = "update"
	OpDelete = "delete"
	OpRead   = "read"
	OpLookup = "lookup"
)

// Request is everything a provider is told about one call.
type Request struct {
	NodeID         uuid.UUID      `json:"node_id"`         // tag every cloud resource with trellis:node_id
	DesiredVersion int64          `json:"desired_version"` // the graph version this call applies
	Operation      string         `json:"operation"`       // create, update, delete, read or lookup
	Token          string         `json:"token"`           // pass it as the cloud's idempotency token; see Error.Unsettled
	Type           string         `json:"type"`            // e.g. AWS::S3::Bucket
	ExternalID     string         `json:"external_id"`     // the cloud's own id; empty until the resource exists
	Target         map[string]any `json:"target"`          // a concrete place, e.g. account and region
	Properties     map[string]any `json:"properties"`      // numbers as json.Number
	Tags           map[string]any `json:"tags"`
	// Repeat means an earlier create with this Token wasn't answered for
	// certain, so it may still be going on.
	Repeat bool `json:"repeat,omitempty"`
	// Previous is what the last finished apply asked for (updates only), so a
	// setting that was taken out can be told from one the cloud added itself.
	// Its references aren't filled in.
	Previous Settings `json:"previous"`
}

// Settings are the part of a request that can change.
type Settings struct {
	Properties map[string]any `json:"properties"`
	Tags       map[string]any `json:"tags"`
}

// Result is a call that went well.
type Result struct {
	ExternalID string         `json:"external_id"`
	Outputs    map[string]any `json:"outputs"` // e.g. the ARN
	// InProgress means started but not finished: ask again with the same
	// request. The other fields are then ignored.
	InProgress bool `json:"in_progress"`
}

// ErrNotFound means the resource no longer exists in the cloud.
var ErrNotFound = errors.New("resource not found")

// Class says what to do about an error.
type Class string

const (
	Transient      Class = "transient"       // it may work later: retried by itself
	ActionRequired Class = "action_required" // someone must fix something first
	Invalid        Class = "invalid"         // only a different request can work
)

// Valid reports whether c is one of the three classes.
func (c Class) Valid() bool { return c == Transient || c == ActionRequired || c == Invalid }

// Error is a classified error. Users see Code and Message on their intent,
// so neither may name the resource or its target.
type Error struct {
	Class   Class  `json:"class"`
	Code    string `json:"code"`
	Message string `json:"message"`
	// Unsettled means the work may be done or still going on: the answer was
	// lost. The next try carries the same Token, with Repeat set. After any
	// other answer the Token is new.
	Unsettled bool `json:"unsettled,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("%s (%s): %s", e.Code, e.Class, e.Message) }

// Classify returns the classified error in err. One a provider didn't
// classify is transient and unsettled: repeating the same call is the safe default.
func Classify(err error) *Error {
	var pe *Error
	if errors.As(err, &pe) {
		return pe
	}
	return &Error{Class: Transient, Code: "UNCLASSIFIED", Message: err.Error(), Unsettled: true}
}
