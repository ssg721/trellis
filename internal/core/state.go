package core

import "time"

// Outcome is what a provider call came back with.
type Outcome string

// Outcomes: success, or one of the three error classes.
const (
	OutcomeOK             Outcome = "ok"
	OutcomeTransient      Outcome = "transient"
	OutcomeActionRequired Outcome = "action_required"
	OutcomeInvalid        Outcome = "invalid"
)

// Retry timing.
const (
	transientBase   = time.Second
	transientMax    = 5 * time.Minute
	blockedInterval = 30 * time.Minute
)

// NextPhase is the node state machine: after a call with this outcome, at
// this attempt number (counting from 1), the node moves to phase and is
// tried again after the delay. The one place readiness is decided.
func NextPhase(o Outcome, attempt int) (phase string, retryAfter time.Duration) {
	switch o {
	case OutcomeOK:
		return "ready", 0
	case OutcomeTransient:
		d := transientBase
		for i := 1; i < attempt && d < transientMax; i++ {
			d *= 2
		}
		if d > transientMax {
			d = transientMax
		}
		return "pending", d
	case OutcomeActionRequired:
		return "blocked", blockedInterval
	default:
		return "failed", 0
	}
}

// RetryInPlace is the wait after a failed call that leaves its node in the
// phase it was in: a delete (the node stays deleting) or a
// refresh read (the node stays ready). No new spec can fix either, so the
// node is never left failed: a transient error backs off as in NextPhase,
// any other waits as long as a blocked node (or POST /retries).
func RetryInPlace(o Outcome, attempt int) time.Duration {
	switch o {
	case OutcomeOK:
		return 0
	case OutcomeTransient:
		_, d := NextPhase(o, attempt)
		return d
	default:
		return blockedInterval
	}
}
