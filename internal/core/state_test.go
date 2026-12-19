package core

import (
	"testing"
	"time"
)

func TestNextPhase(t *testing.T) {
	tests := []struct {
		o       Outcome
		attempt int
		phase   string
		after   time.Duration
	}{
		{OutcomeOK, 1, "ready", 0},
		{OutcomeTransient, 1, "pending", time.Second},
		{OutcomeTransient, 3, "pending", 4 * time.Second},
		{OutcomeTransient, 30, "pending", 5 * time.Minute},
		{OutcomeActionRequired, 1, "blocked", 30 * time.Minute},
		{OutcomeInvalid, 1, "failed", 0},
	}
	for _, tt := range tests {
		p, d := NextPhase(tt.o, tt.attempt)
		if p != tt.phase || d != tt.after {
			t.Errorf("NextPhase(%s, %d) = %s, %s; want %s, %s", tt.o, tt.attempt, p, d, tt.phase, tt.after)
		}
	}
}

// A failed delete or read never fails its node: invalid waits like blocked.
func TestRetryInPlace(t *testing.T) {
	tests := []struct {
		o       Outcome
		attempt int
		after   time.Duration
	}{
		{OutcomeOK, 1, 0},
		{OutcomeTransient, 1, time.Second},
		{OutcomeTransient, 4, 8 * time.Second},
		{OutcomeTransient, 30, 5 * time.Minute},
		{OutcomeActionRequired, 1, 30 * time.Minute},
		{OutcomeInvalid, 1, 30 * time.Minute},
	}
	for _, tt := range tests {
		if d := RetryInPlace(tt.o, tt.attempt); d != tt.after {
			t.Errorf("RetryInPlace(%s, %d) = %s; want %s", tt.o, tt.attempt, d, tt.after)
		}
	}
}
