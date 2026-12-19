package core

import "errors"

// CompileError is a problem the compiler finds, classified like a provider
// error and shown on the intent. Details name vars or envelope
// fields, never resources.
type CompileError struct {
	Class   Outcome
	Code    string
	Message string
	Details []FieldError
}

func (e *CompileError) Error() string { return e.Code + ": " + e.Message }

// ErrGraphChanged means the graph or the intent moved while a compile was
// planned: the plan is stale and must be made again. It is not the intent's
// fault, so it is never shown on the intent.
var ErrGraphChanged = errors.New("the graph changed while the compile was planned")
