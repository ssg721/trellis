// Package reconciler makes the cloud match the graph.
//
// It is level-triggered and stateless: each tick it reads the
// nodes that are due from node_status, calls their provider, and records the
// result. In-flight calls are tracked in memory only, so a crash just means
// the node is dispatched again; providers are idempotent, so that is safe.
// Then it rolls node results up to intents: status, outputs and
// realized_generation.
package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ssg721/trellis/internal/core"
	"github.com/ssg721/trellis/internal/store"
	"github.com/ssg721/trellis/provider"
)

// progressEvery is how long to wait before asking again about work a provider
// started and hasn't finished.
const progressEvery = 5 * time.Second

// Reconciler dispatches nodes and rolls results up to intents.
type Reconciler struct {
	q         *store.Queries
	providers map[string]provider.Provider
	log       *slog.Logger
	batch     int32

	// RefreshEvery is how often a ready node is read again, to notice
	// changes made outside Trellis (an output a dependent uses, a deleted
	// resource). Zero turns reading off.
	RefreshEvery time.Duration

	mu       sync.Mutex
	inFlight map[uuid.UUID]bool
	slots    chan struct{} // bounds concurrent provider calls
	wg       sync.WaitGroup
}

// New returns a reconciler on db, calling providers by name.
func New(db store.DBTX, providers map[string]provider.Provider, log *slog.Logger) *Reconciler {
	return &Reconciler{
		q: store.New(db), providers: providers, log: log, batch: 100, RefreshEvery: 5 * time.Minute,
		inFlight: map[uuid.UUID]bool{}, slots: make(chan struct{}, 16),
	}
}

// Run reconciles until ctx is cancelled, then waits for calls in flight.
func (r *Reconciler) Run(ctx context.Context, every time.Duration) error {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := r.Tick(ctx); err != nil && ctx.Err() == nil {
			r.log.Error("reconcile tick failed", "err", err)
		}
		select {
		case <-ctx.Done():
			r.wg.Wait()
			return nil
		case <-t.C:
		}
	}
}

// Tick does one round: read ready nodes that are due a refresh, mark nodes
// whose dependency outputs changed, start a call for every due node not
// already in flight, then roll up intents. Calls run in the background: a
// slow one doesn't hold up others.
func (r *Reconciler) Tick(ctx context.Context) error {
	if err := r.refresh(ctx); err != nil {
		return err
	}
	if err := r.markStale(ctx); err != nil {
		return err
	}
	due, err := r.q.DueNodes(ctx, r.batch)
	if err != nil {
		return err
	}
	for _, n := range due {
		r.goNode(ctx, n.NodeID, func() error { return r.dispatch(ctx, n) })
	}
	deletes, err := r.q.DueDeletes(ctx, r.batch)
	if err != nil {
		return err
	}
	for _, n := range deletes {
		r.goNode(ctx, n.NodeID, func() error { return r.delete(ctx, n) })
	}
	if err := r.rollUp(ctx); err != nil {
		return err
	}
	return r.rollUpDeletes(ctx)
}

// delete removes one closed node's resource from the cloud. DueDeletes only
// returns a node once nothing that depends on it still exists.
func (r *Reconciler) delete(ctx context.Context, n store.DueDeletesRow) error {
	if n.StartedVersion != nil && n.ExternalID == nil {
		// Its create was never answered for certain. Finish that first, or
		// the resource could appear after the delete, with nobody to own it.
		return r.apply(ctx, store.DueNodesRow{
			GraphID: n.GraphID, NodeID: n.NodeID, DesiredVersion: n.DesiredVersion, StartedVersion: n.StartedVersion,
			CallNumber: n.CallNumber, OpenCall: n.OpenCall, ExternalID: n.ExternalID, Attempts: n.Attempts,
			Provider: n.Provider, Type: n.Type, Target: n.Target,
		}, func(err error) error { return r.recordDeleteError(ctx, n, err) })
	}
	if n.Kind == core.KindLookup {
		return r.forget(ctx, n) // it isn't ours to delete
	}
	p, ok := r.providers[n.Provider]
	if !ok {
		return fmt.Errorf("no provider %q", n.Provider)
	}
	req := newRequest(n.NodeID, n.DesiredVersion, n.CallNumber, provider.OpDelete, n.Type)
	if n.ExternalID != nil {
		req.ExternalID = *n.ExternalID
	}
	if v, err := core.DecodeJSON(n.Target); err == nil {
		req.Target, _ = v.(map[string]any)
	}
	res, err := p.Delete(ctx, req)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return r.recordDeleteError(ctx, n, err)
	}
	if res.InProgress {
		return r.recordInProgress(ctx, n.GraphID, n.NodeID, n.DesiredVersion, nil)
	}
	if err := r.forget(ctx, n); err != nil {
		return err
	}
	r.log.Info("deleted", "node", n.NodeID, "type", n.Type)
	return nil
}

// forget drops the status of a node with nothing left in the cloud.
func (r *Reconciler) forget(ctx context.Context, n store.DueDeletesRow) error {
	_, err := r.q.RemoveNodeStatus(ctx, store.RemoveNodeStatusParams{GraphID: n.GraphID, NodeID: n.NodeID, DesiredVersion: n.DesiredVersion})
	return err
}

// recordDeleteError leaves the node deleting, to be tried again. Transient
// errors back off; anything else waits like a blocked node: 30 minutes, or
// POST /retries. There is no new spec that could fix it, so it is never left
// failed.
func (r *Reconciler) recordDeleteError(ctx context.Context, n store.DueDeletesRow, err error) error {
	pe := provider.Classify(err)
	class := core.Outcome(pe.Class)
	attempt := int(n.Attempts) + 1
	after := core.RetryInPlace(class, attempt)
	last, _ := json.Marshal(map[string]string{"code": pe.Code, "message": pe.Message})
	cls := string(class)
	r.log.Warn("delete failed", "node", n.NodeID, "class", class, "err", err)
	_, dbErr := r.q.RecordDeleteFailure(ctx, store.RecordDeleteFailureParams{
		GraphID: n.GraphID, NodeID: n.NodeID, DesiredVersion: n.DesiredVersion, Settled: !pe.Unsettled,
		ErrorClass: &cls, LastError: last, Attempts: int32(attempt), NextAttemptAt: time.Now().Add(after),
	})
	return dbErr
}

// rollUpDeletes finishes intents whose resources are all deleted, and shows
// the errors of those still stuck.
func (r *Reconciler) rollUpDeletes(ctx context.Context) error {
	intents, err := r.q.DeletingIntents(ctx, r.batch)
	if err != nil {
		return err
	}
	for _, in := range intents {
		left, err := r.q.DeletingNodesForIntent(ctx, in.ID)
		if err != nil {
			return err
		}
		if len(left) == 0 {
			if rows, err := r.q.FinishDelete(ctx, store.FinishDeleteParams{ID: in.ID, Generation: in.Generation}); err != nil {
				return err
			} else if rows > 0 {
				r.log.Info("intent deleted", "intent", in.ID)
			}
			continue
		}
		errs := []map[string]string{}
		seen := map[string]bool{}
		for _, n := range left {
			if n.ErrorClass == nil {
				continue
			}
			var last struct{ Code, Message string }
			_ = json.Unmarshal(n.LastError, &last)
			key := *n.ErrorClass + "|" + last.Code + "|" + last.Message
			if !seen[key] {
				seen[key] = true
				errs = append(errs, map[string]string{"class": *n.ErrorClass, "code": last.Code, "message": last.Message})
			}
		}
		body, err := core.EncodeJSON(errs)
		if err != nil {
			return err
		}
		if _, err := r.q.SetIntentStatus(ctx, store.SetIntentStatusParams{ID: in.ID, Status: "deleting", Errors: body}); err != nil {
			return err
		}
	}
	return nil
}

// goNode runs fn in the background unless the node already has a call in
// flight, with at most cap(slots) calls at once.
func (r *Reconciler) goNode(ctx context.Context, id uuid.UUID, fn func() error) {
	r.mu.Lock()
	busy := r.inFlight[id]
	if !busy {
		r.inFlight[id] = true
	}
	r.mu.Unlock()
	if busy {
		return
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer func() { r.mu.Lock(); delete(r.inFlight, id); r.mu.Unlock() }()
		select {
		case r.slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		defer func() { <-r.slots }()
		if err := fn(); err != nil && ctx.Err() == nil {
			r.log.Error("node call failed", "node", id, "err", err)
		}
	}()
}

// Wait blocks until every call started so far has finished. For tests.
func (r *Reconciler) Wait() { r.wg.Wait() }

// dispatch applies one node, and records how it went.
func (r *Reconciler) dispatch(ctx context.Context, n store.DueNodesRow) error {
	return r.apply(ctx, n, func(err error) error { return r.recordError(ctx, n, err) })
}

// apply makes one Apply call, or one Lookup for a resource that already
// exists, and records its result. fail records an error.
//
// A create is finished before anything else is asked of the node: until the
// provider has answered it for certain, it is repeated with the same token,
// even if the node wants another version by now, or none.
func (r *Reconciler) apply(ctx context.Context, n store.DueNodesRow, fail func(error) error) error {
	p, ok := r.providers[n.Provider]
	if !ok {
		return fail(&provider.Error{Class: provider.Invalid, Code: "UNKNOWN_PROVIDER",
			Message: fmt.Sprintf("no provider %q", n.Provider), Unsettled: n.StartedVersion != nil})
	}
	version := n.DesiredVersion
	if n.StartedVersion != nil && *n.StartedVersion != version {
		version = *n.StartedVersion
		at, err := r.q.NodeAt(ctx, store.NodeAtParams{GraphID: n.GraphID, NodeID: n.NodeID, AtVersion: version})
		if err != nil {
			return err
		}
		n.Properties, n.Tags = at.Properties, at.Tags
	}

	op := provider.OpCreate
	switch {
	case n.Kind == core.KindLookup:
		op = provider.OpLookup
	case n.ExternalID != nil:
		op = provider.OpUpdate
	}
	req := newRequest(n.NodeID, version, n.CallNumber, op, n.Type)
	if err := decode(n.Target, &req.Target); err != nil {
		return err
	}
	if err := decode(n.Properties, &req.Properties); err != nil {
		return err
	}
	if err := decode(n.Tags, &req.Tags); err != nil {
		return err
	}
	// Fill references to other nodes' outputs. DueNodes only
	// returns a node once those nodes are ready.
	inputs, err := r.fillRefs(ctx, n.GraphID, &req, openInputs(n.OpenCall, req.Token))
	if err != nil {
		return fail(&provider.Error{Class: provider.Invalid, Code: "MISSING_OUTPUT", Message: err.Error(), Unsettled: n.StartedVersion != nil})
	}

	open, err := core.EncodeJSON(openCall{Token: req.Token, Inputs: inputs})
	if err != nil {
		return err
	}
	call := p.Apply
	switch op {
	case provider.OpLookup:
		call = p.Lookup
		if n.ExternalID != nil {
			req.ExternalID = *n.ExternalID
		}
	case provider.OpUpdate:
		req.ExternalID = *n.ExternalID
		if err := r.addPrevious(ctx, n, &req); err != nil {
			return err
		}
	case provider.OpCreate:
		if req.Repeat = n.StartedVersion != nil; req.Repeat {
			break
		}
		rows, err := r.q.MarkStarted(ctx, store.MarkStartedParams{GraphID: n.GraphID, NodeID: n.NodeID, DesiredVersion: &version, OpenCall: open})
		if err != nil || rows == 0 { // no rows: a newer compile came in, so the node is due again
			return err
		}
	}

	res, err := call(ctx, req)
	switch {
	case err != nil && ctx.Err() != nil:
		return nil // shutting down: the node stays due and is dispatched again
	case op == provider.OpUpdate && errors.Is(err, provider.ErrNotFound):
		return r.recordGone(ctx, n.GraphID, n.NodeID, n.DesiredVersion)
	case err != nil:
		return r.applyFailed(ctx, n, version, res, err, fail)
	case res.InProgress:
		return r.recordInProgress(ctx, n.GraphID, n.NodeID, n.DesiredVersion, open)
	}
	outs, err := core.EncodeJSON(res.Outputs)
	if err != nil {
		return err
	}
	in, err := core.EncodeJSON(inputs)
	if err != nil {
		return err
	}
	rows, err := r.q.RecordSuccess(ctx, store.RecordSuccessParams{
		GraphID: n.GraphID, NodeID: n.NodeID, Version: &version, ExternalID: &res.ExternalID, Outputs: outs, Inputs: in,
	})
	if err == nil && rows == 0 {
		r.log.Info("result for an older version ignored", "node", n.NodeID, "version", version)
	}
	return err
}

// applyFailed records a failed Apply of version. A resource it left behind
// is remembered, so it is updated or deleted later, not made again.
func (r *Reconciler) applyFailed(ctx context.Context, n store.DueNodesRow, version int32, res provider.Result, err error, fail func(error) error) error {
	var left *string
	if res.ExternalID != "" {
		left = &res.ExternalID
	}
	if version != n.DesiredVersion && !provider.Classify(err).Unsettled {
		r.log.Warn("an older version's create failed; going on", "node", n.NodeID, "version", version, "err", err)
		_, dbErr := r.q.SettleStarted(ctx, store.SettleStartedParams{GraphID: n.GraphID, NodeID: n.NodeID, Version: &version, ExternalID: left})
		return dbErr
	}
	if left != nil {
		if _, dbErr := r.q.RecordLeftBehind(ctx, store.RecordLeftBehindParams{GraphID: n.GraphID, NodeID: n.NodeID, ExternalID: left}); dbErr != nil {
			return dbErr
		}
	}
	return fail(err)
}

// newRequest starts one call on a node, with its idempotency token. The
// caller adds the rest.
func newRequest(node uuid.UUID, version, call int32, operation, typ string) provider.Request {
	return provider.Request{
		NodeID: node, DesiredVersion: int64(version), Operation: operation, Type: typ,
		Token: core.IdempotencyToken(node.String(), int64(version), operation, int64(call)),
	}
}

// addPrevious tells an update what the last finished apply asked for.
func (r *Reconciler) addPrevious(ctx context.Context, n store.DueNodesRow, req *provider.Request) error {
	if n.ObservedVersion == nil {
		return nil
	}
	was, err := r.q.NodeAt(ctx, store.NodeAtParams{GraphID: n.GraphID, NodeID: n.NodeID, AtVersion: *n.ObservedVersion})
	if err != nil {
		return err
	}
	if err := decode(was.Properties, &req.Previous.Properties); err != nil {
		return err
	}
	return decode(was.Tags, &req.Previous.Tags)
}

func decode(raw json.RawMessage, into *map[string]any) error {
	v, err := core.DecodeJSON(raw)
	if err == nil {
		*into, _ = v.(map[string]any)
	}
	return err
}

// recordGone has a resource that no longer exists made again.
func (r *Reconciler) recordGone(ctx context.Context, graphID int64, node uuid.UUID, desiredVersion int32) error {
	r.log.Warn("resource gone from the cloud; applying it again", "node", node)
	if _, err := r.q.MarkNodePending(ctx, store.MarkNodePendingParams{GraphID: graphID, NodeID: node, DesiredVersion: desiredVersion}); err != nil {
		return err
	}
	return r.markIntentsPending(ctx, graphID, []uuid.UUID{node})
}

// openCall is a call whose result isn't known yet, and the dependency outputs
// it was sent with.
type openCall struct {
	Token  string         `json:"token"`
	Inputs map[string]any `json:"inputs"`
}

// openInputs returns what the open call was sent with, if token is its token.
func openInputs(raw json.RawMessage, token string) map[string]any {
	var v map[string]any
	if len(raw) == 0 || decode(raw, &v) != nil || v["token"] != token {
		return nil
	}
	inputs, _ := v["inputs"].(map[string]any)
	return inputs
}

// recordInProgress frees the node until it is time to ask the provider again.
func (r *Reconciler) recordInProgress(ctx context.Context, graphID int64, node uuid.UUID, desiredVersion int32, open json.RawMessage) error {
	_, err := r.q.RecordInProgress(ctx, store.RecordInProgressParams{
		GraphID: graphID, NodeID: node, DesiredVersion: desiredVersion, OpenCall: open, NextAttemptAt: time.Now().Add(progressEvery),
	})
	return err
}

// fillRefs replaces the references in a request's properties and tags with
// the outputs they point at, and returns every value it used. open holds the
// values of the call this one repeats, if any: those stay as they were.
func (r *Reconciler) fillRefs(ctx context.Context, graphID int64, req *provider.Request, open map[string]any) (map[string]any, error) {
	ids := core.RefNodes(map[string]any{"p": req.Properties, "t": req.Tags})
	if len(ids) == 0 {
		return map[string]any{}, nil
	}
	uids := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		u, err := uuid.Parse(id)
		if err != nil {
			return nil, err
		}
		uids = append(uids, u)
	}
	rows, err := r.q.NodeOutputs(ctx, store.NodeOutputsParams{GraphID: graphID, NodeIds: uids})
	if err != nil {
		return nil, err
	}
	outs := map[string]map[string]any{}
	for _, row := range rows {
		v, err := core.DecodeJSON(row.Outputs)
		if err != nil {
			return nil, err
		}
		outs[row.NodeID.String()], _ = v.(map[string]any)
	}
	lookup := func(node, output string) (any, bool) {
		if v, ok := open[node+"."+output]; ok {
			return v, true
		}
		v, ok := outs[node][output]
		return v, ok
	}
	props, inputs, err := core.FillRefs(req.Properties, lookup)
	if err != nil {
		return nil, err
	}
	tags, tagInputs, err := core.FillRefs(req.Tags, lookup)
	if err != nil {
		return nil, err
	}
	for k, v := range tagInputs {
		inputs[k] = v
	}
	req.Properties, _ = props.(map[string]any)
	req.Tags, _ = tags.(map[string]any)
	return inputs, nil
}

// refresh reads ready nodes not observed for RefreshEvery. A changed output
// is recorded, so dependents that used it are applied again; a resource
// that is gone is applied again itself.
func (r *Reconciler) refresh(ctx context.Context) error {
	if r.RefreshEvery <= 0 {
		return nil
	}
	before := time.Now().Add(-r.RefreshEvery)
	due, err := r.q.RefreshDue(ctx, store.RefreshDueParams{ObservedBefore: &before, MaxRows: r.batch})
	if err != nil {
		return err
	}
	for _, n := range due {
		r.goNode(ctx, n.NodeID, func() error { return r.read(ctx, n) })
	}
	return nil
}

func (r *Reconciler) read(ctx context.Context, n store.RefreshDueRow) error {
	p, ok := r.providers[n.Provider]
	if !ok {
		return fmt.Errorf("no provider %q", n.Provider)
	}
	req := newRequest(n.NodeID, n.DesiredVersion, n.CallNumber, provider.OpRead, n.Type)
	if n.ExternalID != nil {
		req.ExternalID = *n.ExternalID
	}
	if err := decode(n.Target, &req.Target); err != nil {
		return err
	}
	call := p.Read
	if n.Kind == core.KindLookup {
		// Look again: what matches may have changed.
		call, req.Operation = p.Lookup, provider.OpLookup
		at, err := r.q.NodeAt(ctx, store.NodeAtParams{GraphID: n.GraphID, NodeID: n.NodeID, AtVersion: n.DesiredVersion})
		if err != nil {
			return err
		}
		if err := decode(at.Properties, &req.Properties); err != nil {
			return err
		}
		if _, err := r.fillRefs(ctx, n.GraphID, &req, nil); err != nil {
			return err
		}
	}
	res, err := call(ctx, req)
	if err != nil && !errors.Is(err, provider.ErrNotFound) {
		if ctx.Err() != nil {
			return nil
		}
		// The node stays ready; the next read waits (core.RetryInPlace), so
		// an outage isn't read again on every tick.
		class := core.Outcome(provider.Classify(err).Class)
		attempt := int(n.Attempts) + 1
		after := core.RetryInPlace(class, attempt)
		r.log.Warn("read failed", "node", n.NodeID, "class", class, "retry_in", after, "err", err)
		_, dbErr := r.q.RecordReadFailure(ctx, store.RecordReadFailureParams{
			GraphID: n.GraphID, NodeID: n.NodeID, DesiredVersion: n.DesiredVersion,
			Attempts: int32(attempt), NextAttemptAt: time.Now().Add(after),
		})
		return dbErr
	}
	if errors.Is(err, provider.ErrNotFound) {
		return r.recordGone(ctx, n.GraphID, n.NodeID, n.DesiredVersion)
	}
	outs, err := core.EncodeJSON(res.Outputs)
	if err != nil {
		return err
	}
	if n.Kind == core.KindManaged && drifted(n.Settings, n.Outputs, outs) {
		r.log.Warn("changed outside Trellis; putting it back", "node", n.NodeID, "type", n.Type)
		if _, err := r.q.MarkDrifted(ctx, store.MarkDriftedParams{GraphID: n.GraphID, NodeID: n.NodeID, DesiredVersion: n.DesiredVersion}); err != nil {
			return err
		}
		return r.markIntentsPending(ctx, n.GraphID, []uuid.UUID{n.NodeID})
	}
	changed := !sameAnyOrder(n.Outputs, outs)
	if _, err := r.q.RecordRead(ctx, store.RecordReadParams{GraphID: n.GraphID, NodeID: n.NodeID, DesiredVersion: n.DesiredVersion, Outputs: outs, ExternalID: res.ExternalID}); err != nil {
		return err
	}
	if changed {
		r.log.Info("outputs changed outside Trellis", "node", n.NodeID)
		return r.markIntentsPending(ctx, n.GraphID, []uuid.UUID{n.NodeID})
	}
	return nil
}

// drifted reports whether a setting the template makes is no longer what it
// was after the last apply. It compares with that, not with what was asked
// for: a cloud may write a value its own way, and that isn't a change. Lists
// may come back in another order, and that isn't one either.
func drifted(settings []string, before, now []byte) bool {
	var was, is map[string]any
	if decode(before, &was) != nil || decode(now, &is) != nil {
		return false
	}
	for _, name := range settings {
		if unordered(was[name]) != unordered(is[name]) {
			return true
		}
	}
	return false
}

// unordered writes a value so that the order of its lists doesn't matter.
func unordered(v any) string {
	switch v := v.(type) {
	case map[string]any:
		parts := make([]string, 0, len(v))
		for k, e := range v {
			parts = append(parts, strconv.Quote(k)+":"+unordered(e))
		}
		slices.Sort(parts)
		return "{" + strings.Join(parts, ",") + "}"
	case []any:
		parts := make([]string, len(v))
		for i, e := range v {
			parts[i] = unordered(e)
		}
		slices.Sort(parts)
		return "[" + strings.Join(parts, ",") + "]"
	case string:
		return strconv.Quote(v)
	}
	return fmt.Sprint(v)
}

// markStale sends nodes whose dependency outputs changed back to pending.
func (r *Reconciler) markStale(ctx context.Context) error {
	rows, err := r.q.MarkStaleInputs(ctx)
	if err != nil {
		return err
	}
	byGraph := map[int64][]uuid.UUID{}
	for _, row := range rows {
		r.log.Info("a dependency's output changed; applying again", "node", row.NodeID)
		byGraph[row.GraphID] = append(byGraph[row.GraphID], row.NodeID)
	}
	for g, ids := range byGraph {
		if err := r.markIntentsPending(ctx, g, ids); err != nil {
			return err
		}
	}
	return nil
}

// markIntentsPending flags the intents using these nodes for roll-up: their
// status shows pending until the change has been applied, and their outputs
// are filled again.
func (r *Reconciler) markIntentsPending(ctx context.Context, graphID int64, ids []uuid.UUID) error {
	_, err := r.q.MarkIntentsPending(ctx, store.MarkIntentsPendingParams{GraphID: graphID, NodeIds: ids})
	return err
}

// sameAnyOrder compares two JSON values, whatever the order of their lists.
func sameAnyOrder(a, b []byte) bool {
	x, errX := core.DecodeJSON(a)
	y, errY := core.DecodeJSON(b)
	return errX == nil && errY == nil && unordered(x) == unordered(y)
}

// recordError moves the node through the state machine.
func (r *Reconciler) recordError(ctx context.Context, n store.DueNodesRow, err error) error {
	pe := provider.Classify(err)
	class := core.Outcome(pe.Class)
	attempt := int(n.Attempts) + 1
	phase, after := core.NextPhase(class, attempt)
	last, _ := json.Marshal(map[string]string{"code": pe.Code, "message": pe.Message})
	cls := string(class)
	r.log.Warn("provider error", "node", n.NodeID, "class", class, "phase", phase, "err", err)
	_, dbErr := r.q.RecordFailure(ctx, store.RecordFailureParams{
		GraphID: n.GraphID, NodeID: n.NodeID, DesiredVersion: n.DesiredVersion, Settled: !pe.Unsettled,
		Phase: phase, ErrorClass: &cls, LastError: last, Attempts: int32(attempt),
		NextAttemptAt: time.Now().Add(after),
	})
	return dbErr
}

// rollUp sets each unrealised intent's status and errors, and once all its
// nodes are applied, its outputs and realized_generation. The one place an intent's
// status changes in the reconciler.
func (r *Reconciler) rollUp(ctx context.Context) error {
	intents, err := r.q.IntentsToRealize(ctx, r.batch)
	if err != nil {
		return err
	}
	for _, in := range intents {
		if err := r.rollUpOne(ctx, in); err != nil {
			r.log.Error("roll-up failed", "intent", in.ID, "err", err)
		}
	}
	return nil
}

func (r *Reconciler) rollUpOne(ctx context.Context, in store.IntentsToRealizeRow) error {
	nodes, err := r.q.IntentNodeStatus(ctx, in.ID)
	if err != nil {
		return err
	}
	status := "ready"
	nodeOutputs := map[string]map[string]any{}
	errs := []map[string]string{}
	seen := map[string]bool{}
	for _, n := range nodes {
		if n.ErrorClass != nil && n.Phase != "ready" {
			// The class and the provider's code and message: never the
			// resource's name.
			var last struct{ Code, Message string }
			_ = json.Unmarshal(n.LastError, &last)
			key := *n.ErrorClass + "|" + last.Code + "|" + last.Message
			if !seen[key] {
				seen[key] = true
				errs = append(errs, map[string]string{"class": *n.ErrorClass, "code": last.Code, "message": last.Message})
			}
		}
		switch {
		case n.Phase == "failed":
			status = "failed"
		case n.Phase == "blocked" && status != "failed":
			status = "blocked"
		case n.Phase != "ready" || n.ObservedVersion == nil || *n.ObservedVersion != n.DesiredVersion:
			if status == "ready" {
				status = "pending"
			}
		}
		v, err := core.DecodeJSON(n.Outputs)
		if err != nil {
			return err
		}
		nodeOutputs[n.ResourceName], _ = v.(map[string]any)
	}
	if status != "ready" {
		body, err := core.EncodeJSON(errs)
		if err != nil {
			return err
		}
		_, err = r.q.SetIntentStatus(ctx, store.SetIntentStatusParams{ID: in.ID, Status: status, Errors: body})
		return err
	}

	// The output expressions the compile wrote for this generation: the
	// template's, or what its type's compiler made.
	exprs := map[string]any{}
	if len(in.CompiledOutputs) > 0 {
		e, err := core.DecodeJSON(in.CompiledOutputs)
		if err != nil {
			return err
		}
		exprs, _ = e.(map[string]any)
	}
	v, err := core.DecodeJSON(in.Vars)
	if err != nil {
		return err
	}
	vars, _ := v.(map[string]any)
	outputs, err := core.RenderOutputs(exprs, vars, nodeOutputs)
	if err != nil {
		return err
	}
	body, err := core.EncodeJSON(outputs)
	if err != nil {
		return err
	}
	rows, err := r.q.SetIntentRealized(ctx, store.SetIntentRealizedParams{ID: in.ID, Generation: in.CompiledGeneration, Outputs: body})
	if err == nil && rows > 0 {
		r.log.Info("intent ready", "intent", in.ID, "generation", in.CompiledGeneration)
	}
	return err
}
