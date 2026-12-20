// Package compiler turns what a user asks for into what the graph must hold.
// For each intent it answers four questions, in order (plan, in
// pipeline.go):
//
//  1. What does the user want?     the intent type's resources
//  2. In which environment?        a concrete target for each role
//  3. What is there already?       nodes to reuse, or to share
//  4. So what must change?         plan.Diff
//
// Then it saves the change in one call to trellis.apply_change, which takes
// the graph row lock. A compile that finds nothing to change touches no graph
// row at all.
//
// It never calls a cloud: the reconciler and its providers do, and they make
// each call safe to repeat.
package compiler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ssg721/trellis/internal/compiler/intenttype"
	"github.com/ssg721/trellis/internal/compiler/resolver"
	"github.com/ssg721/trellis/internal/core"
	"github.com/ssg721/trellis/internal/store"
)

// How long a failed compile of one generation waits before it is tried
// again, by class. Invalid waits for a new spec.
const (
	holdTransient      = 5 * time.Second
	holdActionRequired = 30 * time.Minute
)

// Compiler compiles intents.
type Compiler struct {
	q           *store.Queries
	intentTypes intenttype.Registry // what each intent type wants
	resolvers   resolver.Registry   // where each role goes
	log         *slog.Logger
	batch       int32
	cache       *cache // shared by every copy (on), so the API's requests share it too
	lockFirst   bool   // lock the graph before reading it, not only to write it (CommitLocked)
}

// New returns a compiler on db. Intent types that name a compiler are
// compiled with intentTypes; roles are placed with resolvers.
func New(db store.DBTX, resolvers resolver.Registry, intentTypes intenttype.Registry, log *slog.Logger) *Compiler {
	return &Compiler{q: store.New(db), intentTypes: intentTypes, resolvers: resolvers, log: log, batch: 50, cache: &cache{}}
}

// Run polls for work until ctx is cancelled: Postgres is the queue.
func (c *Compiler) Run(ctx context.Context, every time.Duration) error {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if _, err := c.Tick(ctx); err != nil && ctx.Err() == nil {
			c.log.Error("compile tick failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Tick compiles every intent that is due and returns how many it compiled.
func (c *Compiler) Tick(ctx context.Context) (int, error) {
	ids, err := c.q.IntentsToCompile(ctx, c.batch)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		if err := c.Compile(ctx, id); err != nil {
			c.log.Error("compile failed", "intent", id, "err", err)
			continue
		}
		n++
	}
	return n, nil
}

// Compile brings one intent's resources in the graph up to its generation.
// trellis-compiler calls it: a classified error is held on the intent, and a
// compile the graph moved under is left for the next tick.
func (c *Compiler) Compile(ctx context.Context, id uuid.UUID) error {
	in, err := c.compile(ctx, id)
	var ce *core.CompileError
	if errors.As(err, &ce) {
		return c.hold(ctx, in, ce)
	}
	if errors.Is(err, core.ErrGraphChanged) {
		c.log.Info("compile skipped; the next tick plans again", "intent", id, "err", err)
		return nil
	}
	return err
}

// Commit compiles one stored intent through db, the API's request
// transaction. Unlike Compile it holds
// nothing: a *core.CompileError and core.ErrGraphChanged come back to the
// caller, which may refuse the request or call Hold.
func (c *Compiler) Commit(ctx context.Context, db store.DBTX, id uuid.UUID) error {
	_, err := c.on(db).compile(ctx, id)
	return err
}

// CommitLocked is Commit for a plan that lost a race: it locks the graph before
// it reads it, so nothing can move under the plan again. Other writers wait
// meanwhile, so it isn't for a first attempt. db must be a transaction, or the
// lock is gone at once.
func (c *Compiler) CommitLocked(ctx context.Context, db store.DBTX, id uuid.UUID) error {
	locked := c.on(db)
	locked.lockFirst = true
	_, err := locked.compile(ctx, id)
	return err
}

// Hold records ce on the intent through db and holds its current generation,
// as Compile does. The caller must hold the intent's row (it wrote it in the
// same transaction), so the generation read here is the one compiled.
func (c *Compiler) Hold(ctx context.Context, db store.DBTX, id uuid.UUID, ce *core.CompileError) error {
	cc := c.on(db)
	row, err := cc.q.GetIntent(ctx, id)
	if err != nil {
		return err
	}
	return cc.hold(ctx, intent{id: id, generation: row.Generation, deleting: row.DeleteRequestedAt != nil}, ce)
}

// on returns a compiler that reads and writes through db.
func (c *Compiler) on(db store.DBTX) *Compiler {
	cc := *c
	cc.q = store.New(db)
	return &cc
}

// hold records a classified compile error on the intent and holds this
// generation: invalid until a new spec, action_required for 30 minutes or
// until POST /retries, transient briefly.
func (c *Compiler) hold(ctx context.Context, in intent, ce *core.CompileError) error {
	status, until := "pending", time.Now().Add(holdTransient)
	switch ce.Class {
	case core.OutcomeInvalid:
		status, until = "failed", time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	case core.OutcomeActionRequired:
		status, until = "blocked", time.Now().Add(holdActionRequired)
	}
	if in.deleting {
		status = "deleting"
	}
	msg := ce.Message
	if len(ce.Details) > 0 {
		var fields []string
		for _, d := range ce.Details {
			fields = append(fields, d.Field)
		}
		msg += " (" + strings.Join(fields, ", ") + ")"
	}
	errs, err := json.Marshal([]map[string]string{{"class": string(ce.Class), "code": ce.Code, "message": msg}})
	if err != nil {
		return err
	}
	c.log.Warn("compile held", "intent", in.id, "generation", in.generation, "code", ce.Code, "class", ce.Class)
	_, err = c.q.HoldCompile(ctx, store.HoldCompileParams{ID: in.id, Generation: &in.generation, Status: status, Errors: errs, Until: &until})
	return err
}
