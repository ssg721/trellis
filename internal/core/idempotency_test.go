package core

import (
	"regexp"
	"testing"
)

func TestIdempotencyToken(t *testing.T) {
	const node = "6f1c2a8e-3b4d-4c5e-9f00-112233445566"
	a := IdempotencyToken(node, 3, "create", 0)
	if a != IdempotencyToken(node, 3, "create", 0) {
		t.Fatal("the same call must give the same token")
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(a) {
		t.Fatalf("token %q: want 32 hex characters", a)
	}
	for name, other := range map[string]string{
		"call":      IdempotencyToken(node, 3, "create", 1),
		"version":   IdempotencyToken(node, 4, "create", 0),
		"operation": IdempotencyToken(node, 3, "update", 0),
		"node":      IdempotencyToken("6f1c2a8e-3b4d-4c5e-9f00-112233445567", 3, "create", 0),
	} {
		if other == a {
			t.Errorf("another %s must give another token", name)
		}
	}
}
