-- Queries the compiler uses.

-- name: IntentsToCompile :many
-- Intents whose latest spec isn't in the graph yet.
SELECT id
FROM trellis.intents
WHERE generation > compiled_generation AND deleted_at IS NULL
  -- Not while a failed compile of this generation is held.
  AND NOT (COALESCE(compile_held_generation, 0) = generation AND compile_held_until > now())
ORDER BY updated_at
LIMIT $1;

-- name: GetGraphByType :one
SELECT id FROM trellis.graph WHERE graph_type = $1;

-- name: InsertGraph :one
INSERT INTO trellis.graph (graph_type) VALUES ($1)
ON CONFLICT (graph_type) DO NOTHING
RETURNING id;

-- name: LiveNodesForIntent :many
-- The live node behind each of an intent's resources.
SELECT m.resource_name, m.role, n.node_id, n.provider, n.type, n.kind,
       n.target, n.identity, n.properties, n.tags, n.dimensions,
       (SELECT count(*) FROM trellis.node_membership m2
         WHERE m2.graph_id = m.graph_id AND m2.node_id = m.node_id)::integer AS members
FROM trellis.node_membership m
JOIN trellis.node n
  ON n.graph_id = m.graph_id AND n.node_id = m.node_id AND upper_inf(n.version)
WHERE m.intent_id = $1
ORDER BY m.resource_name;

-- name: ApplyChange :one
-- The one graph commit: see trellis.apply_change in sql/schema.sql.
SELECT trellis.apply_change(CAST(@change AS jsonb))::integer AS version;

-- name: MarkCompiled :execrows
-- A compile with nothing to write: record the generation without touching
-- the graph. Guarded like apply_change, so a stale compile changes nothing.
UPDATE trellis.intents
SET compiled_generation = @generation,
    resolved = COALESCE(CAST(sqlc.narg(resolved) AS jsonb), resolved),
    compiled_outputs = COALESCE(CAST(sqlc.narg(compiled_outputs) AS jsonb), compiled_outputs),
    compile_held_generation = NULL, compile_held_until = NULL,
    updated_at = now()
WHERE id = @id AND compiled_generation < @generation AND generation >= @generation
  AND deleted_at IS NULL;

-- name: LiveEdgesForIntent :many
-- The live edges from the nodes an intent owns. A consumer never manages
-- the edges of a shared node: its owner does.
SELECT e.edge_id, e.from_node_id, e.to_node_id
FROM trellis.edge e
JOIN trellis.node_membership m
  ON m.graph_id = e.graph_id AND m.node_id = e.from_node_id
 AND m.intent_id = @intent_id AND m.role = 'owner'
WHERE upper_inf(e.version)
ORDER BY e.edge_id;

-- name: LiveNodesByIdentity :many
-- The live node with each wanted identity, if any: shared resources other
-- intents already own. One query for all of an intent's shared
-- resources. @wanted is [{resource_name, type, identity}].
SELECT w.resource_name::text AS resource_name,
       n.node_id, n.provider, n.type, n.kind, n.target, n.identity, n.properties, n.tags, n.dimensions
FROM jsonb_to_recordset(CAST(@wanted AS jsonb)) AS w(resource_name text, type text, identity jsonb)
JOIN trellis.node n
  ON n.graph_id = @graph_id AND n.type = w.type AND n.identity = w.identity
 AND upper_inf(n.version)
ORDER BY w.resource_name;

-- name: HoldCompile :execrows
-- A compile failed with a classified error: show it on the intent, and
-- don't try this generation again until @until.
UPDATE trellis.intents
SET status = @status, errors = CAST(@errors AS jsonb),
    compile_held_generation = @generation, compile_held_until = @until, updated_at = now()
WHERE id = @id AND generation = @generation AND compiled_generation < @generation;

-- name: TeamTargets :many
-- The partial targets a team may use. None: unrestricted.
SELECT target FROM trellis.team_targets WHERE team = $1 ORDER BY target;
