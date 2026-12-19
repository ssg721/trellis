package compiler

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/ssg721/trellis/internal/core"
	"github.com/ssg721/trellis/internal/store"
)

// cache holds what a compile reads that never changes, so a compile asks
// Postgres only for what can:
//   - published template versions, by name@version: Postgres refuses any
//     change to one (intent_definitions_guard). The raw JSON is kept and
//     parsed on each compile, so no compile can change another's copy.
//   - graph ids, by graph type: a graph row is never deleted or renamed.
type cache struct {
	templates sync.Map // "name@version" → []byte
	graphs    sync.Map // graph type → int64
}

// template returns a published version's template, from Postgres only the
// first time.
func (c *Compiler) template(ctx context.Context, name string, version int32) (*core.CompiledTemplate, error) {
	key := fmt.Sprintf("%s@%d", name, version)
	if raw, ok := c.cache.templates.Load(key); ok {
		return core.ParseCompiledTemplate(raw.([]byte))
	}
	def, err := c.q.GetDefinitionVersion(ctx, store.GetDefinitionVersionParams{Name: name, Version: version})
	if err != nil {
		return nil, fmt.Errorf("definition %s: %w", key, err)
	}
	raw := []byte(def.Template)
	c.cache.templates.Store(key, raw)
	return core.ParseCompiledTemplate(raw)
}

// graph returns the id of a graph type's graph, making it the first time.
// Once found, from Postgres never again. A graph this call makes is not
// cached: it may be in a request transaction that rolls back, and the next
// compile finds it anyway.
func (c *Compiler) graph(ctx context.Context, graphType string) (int64, error) {
	if id, ok := c.cache.graphs.Load(graphType); ok {
		return id.(int64), nil
	}
	id, err := c.q.GetGraphByType(ctx, graphType)
	if err == nil {
		c.cache.graphs.Store(graphType, id)
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	id, err = c.q.InsertGraph(ctx, graphType)
	if errors.Is(err, pgx.ErrNoRows) { // created concurrently
		return c.q.GetGraphByType(ctx, graphType)
	}
	return id, err
}
