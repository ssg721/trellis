package compiler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ssg721/trellis/internal/compiler/plan"
	"github.com/ssg721/trellis/internal/core"
	"github.com/ssg721/trellis/internal/store"
)

// intent is what a compile needs to know about one stored intent.
type intent struct {
	id          uuid.UUID
	team        string
	definition  string
	version     int32
	vars        map[string]any
	environment core.Resolved // what earlier compiles resolved: frozen
	deleting    bool
	generation  int64
	upToDate    bool // the graph already holds this generation
}

// compile brings one intent's part of the graph up to its generation. It
// returns the intent it read, so a caller can hold the same generation.
func (c *Compiler) compile(ctx context.Context, id uuid.UUID) (intent, error) {
	in, err := c.load(ctx, id)
	if err != nil || in.upToDate {
		return in, err
	}
	change, err := c.plan(ctx, in)
	if err != nil {
		return in, err
	}
	return in, c.save(ctx, in, change)
}

// plan turns one intent into the change its part of the graph needs. A
// problem the user or an operator can fix comes back as *core.CompileError.
func (c *Compiler) plan(ctx context.Context, in intent) (plan.GraphChange, error) {
	tmpl, err := c.template(ctx, in.definition, in.version)
	if err != nil {
		return plan.GraphChange{}, err
	}
	graphID, err := c.graph(ctx, tmpl.GraphType)
	if err != nil {
		return plan.GraphChange{}, err
	}

	// 1 and 2. What the user wants, in their environment.
	wanted, err := c.wanted(ctx, in, tmpl)
	if err != nil {
		return plan.GraphChange{}, err
	}
	// 3. What is there already, and who takes over what this intent leaves.
	if c.lockFirst {
		if err := c.q.LockGraph(ctx, graphID); err != nil {
			return plan.GraphChange{}, err
		}
	}
	current, err := c.current(ctx, in, graphID, wanted.resources)
	if err != nil {
		return plan.GraphChange{}, err
	}
	if current.Heirs, err = c.heirs(ctx, graphID, current.Leaving(wanted.resources)); err != nil {
		return plan.GraphChange{}, err
	}
	// 4. So what must change.
	change, err := plan.Diff(current, wanted.resources, uuid.NewString)
	if err != nil {
		return plan.GraphChange{}, err
	}

	change.GraphID, change.IntentID, change.Generation = graphID, in.id.String(), in.generation
	change.Resolved, change.Outputs = wanted.environment, wanted.outputs
	return change, nil
}

// desired is everything an intent wants.
type desired struct {
	resources   []core.Rendered
	environment core.Resolved
	outputs     map[string]any // expressions the reconciler fills once the resources exist
}

// wanted works out what the intent wants. A deleted intent wants nothing, so
// the plan closes all it has.
func (c *Compiler) wanted(ctx context.Context, in intent, tmpl *core.CompiledTemplate) (desired, error) {
	if in.deleting {
		return desired{environment: in.environment}, nil
	}
	// Which resources: the template's own, or what its Go compiler makes.
	tmpl, err := c.intentTypes.Compile(tmpl, in.vars)
	if err != nil {
		return desired{}, err
	}
	// Where they go. Slow work, so it happens before any lock.
	environment, err := c.environment(ctx, in, tmpl)
	if err != nil {
		return desired{}, err
	}
	// The same resources with the user's values filled in, each with its
	// identity: what makes a repeated compile find the same node.
	resources, err := core.Render(tmpl, in.id.String(), in.vars, environment)
	if err != nil {
		return desired{}, err
	}
	return desired{resources: resources, environment: environment, outputs: tmpl.Outputs}, nil
}

// load reads one intent.
func (c *Compiler) load(ctx context.Context, id uuid.UUID) (intent, error) {
	row, err := c.q.GetIntent(ctx, id)
	if err != nil {
		return intent{}, err
	}
	return readIntent(row)
}

// readIntent takes from a stored intent what a compile needs to know.
func readIntent(row store.TrellisIntent) (intent, error) {
	in := intent{
		id: row.ID, team: row.Team, definition: row.Definition, version: row.Version,
		environment: core.Resolved{}, deleting: row.DeleteRequestedAt != nil, generation: row.Generation,
		upToDate: row.DeletedAt != nil || row.CompiledGeneration >= row.Generation,
	}
	if !in.deleting {
		vars, err := core.DecodeJSON(row.Vars)
		if err != nil {
			return in, err
		}
		in.vars, _ = vars.(map[string]any)
	}
	if len(row.Resolved) > 0 && string(row.Resolved) != "null" {
		dec := json.NewDecoder(bytes.NewReader(row.Resolved))
		dec.UseNumber()
		if err := dec.Decode(&in.environment); err != nil {
			return in, fmt.Errorf("intents.resolved: %w", err)
		}
	}
	return in, nil
}

// save writes the change. With nothing to change it only records that this
// generation is compiled, and leaves the graph alone.
func (c *Compiler) save(ctx context.Context, in intent, change plan.GraphChange) error {
	if change.Empty() {
		return c.markCompiled(ctx, in, change)
	}
	body, err := json.Marshal(change)
	if err != nil {
		return err
	}
	handover, err := json.Marshal(change.Handover)
	if err != nil {
		return err
	}
	version, err := c.q.ApplyChange(ctx, store.ApplyChangeParams{Change: body, Handover: handover})
	if err != nil {
		return applyError(err, in.generation)
	}
	c.log.Info("compiled", "intent", in.id, "generation", in.generation, "graph_version", version,
		"opened", len(change.Open), "closed", len(change.Close), "edges", len(change.OpenEdges))
	for _, h := range change.Handover {
		c.log.Info("handed over", "node", h.NodeID, "from", in.id, "to", h.IntentID, "graph_version", version)
	}
	return nil
}

func (c *Compiler) markCompiled(ctx context.Context, in intent, change plan.GraphChange) error {
	resolved, err := json.Marshal(change.Resolved)
	if err != nil {
		return err
	}
	var outputs json.RawMessage
	if change.Outputs != nil {
		if outputs, err = core.EncodeJSON(change.Outputs); err != nil {
			return err
		}
	}
	rows, err := c.q.MarkCompiled(ctx, store.MarkCompiledParams{ID: in.id, Generation: in.generation, Resolved: resolved, CompiledOutputs: outputs})
	if err == nil && rows == 0 {
		c.log.Info("stale compile skipped", "intent", in.id, "generation", in.generation)
	}
	return err
}

// applyError says what a refused apply_change means. Its guards run under
// the graph lock, so they catch what changed after this compile read the graph.
func applyError(err error, generation int64) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "TR001":
			return fmt.Errorf("stale compile of generation %d: %w", generation, core.ErrGraphChanged)
		case "TR002", "TR003", "23505": // a shared node was joined, left, handed over or created by another intent: plan again
			return fmt.Errorf("graph moved under the compile (%s): %w", pgErr.Code, core.ErrGraphChanged)
		case "42883": // undefined_function
			return fmt.Errorf("the database is from an older version of Trellis; run trellis-db setup: %w", err)
		}
	}
	return fmt.Errorf("apply_change: %w", err)
}
