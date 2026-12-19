// Package providertest checks that a provider keeps the contract. Every
// provider runs it in its own tests, so the rules are written once.
package providertest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ssg721/trellis/provider"
)

// Contract creates, repeats, updates, reads and deletes one resource of type
// typ. properties returns what it should have at version 1 and version 2.
func Contract(t *testing.T, p provider.Provider, typ string, target map[string]any, properties func(version int) map[string]any) {
	t.Helper()
	ctx := context.Background()
	req := provider.Request{NodeID: uuid.New(), DesiredVersion: 1, Operation: provider.OpCreate, Token: uuid.NewString(),
		Type: typ, Target: target, Properties: properties(1)}

	if _, err := p.Read(ctx, req); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("read before create: want ErrNotFound, got %v", err)
	}

	// The same create twice, as after a crash, makes one resource.
	first := finish(t, p.Apply, req)
	if first.ExternalID == "" || len(first.Outputs) == 0 {
		t.Fatalf("a created resource needs an external id and outputs: %+v", first)
	}
	repeated := req
	repeated.Repeat = true
	if again := finish(t, p.Apply, repeated); again.ExternalID != first.ExternalID {
		t.Errorf("a repeated create made a second resource: %s, then %s", first.ExternalID, again.ExternalID)
	}

	update := req
	update.DesiredVersion, update.Operation, update.Token = 2, provider.OpUpdate, uuid.NewString()
	update.ExternalID, update.Properties = first.ExternalID, properties(2)
	update.Previous.Properties = properties(1)
	if res := finish(t, p.Apply, update); res.ExternalID != first.ExternalID {
		t.Errorf("an update replaced the resource: %s, then %s", first.ExternalID, res.ExternalID)
	}
	read := update
	read.Operation = provider.OpRead
	if res, err := p.Read(ctx, read); err != nil || res.InProgress || res.ExternalID != first.ExternalID {
		t.Errorf("read: %+v %v", res, err)
	}

	// Deleting twice succeeds twice.
	del := update
	del.DesiredVersion, del.Operation, del.Token = 3, provider.OpDelete, uuid.NewString()
	finish(t, p.Delete, del)
	finish(t, p.Delete, del)
	if _, err := p.Read(ctx, read); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("read after delete: want ErrNotFound, got %v", err)
	}
	// An update never makes the resource again by itself: Trellis decides.
	update.Token = uuid.NewString()
	if _, err := p.Apply(ctx, update); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("update after delete: want ErrNotFound, got %v", err)
	}
}

// finish repeats a call, as the reconciler does, until it isn't in progress.
func finish(t *testing.T, call func(context.Context, provider.Request) (provider.Result, error), req provider.Request) provider.Result {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Minute); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		res, err := call(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: %v", req.Operation, err)
		}
		if !res.InProgress {
			return res
		}
		req.Repeat = req.Operation == provider.OpCreate // as the reconciler does
	}
	t.Fatalf("%s: still in progress", req.Operation)
	return provider.Result{}
}
