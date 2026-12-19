-- Queries for the operator views: GET /v1/resources and GET /v1/graph.

-- name: ListResources :many
-- Live resources matching every filter given, in node_id order, after a cursor.
SELECT g.graph_type, n.node_id, n.provider, n.type, n.kind, n.target, n.dimensions,
       lower(n.version)::integer AS since_version,
       s.phase, s.external_id, s.outputs, s.error_class, s.last_error,
       (SELECT m.intent_id FROM trellis.node_membership m
         WHERE m.graph_id = n.graph_id AND m.node_id = n.node_id AND m.role = 'owner') AS owner,
       COALESCE((SELECT array_agg(m.intent_id ORDER BY m.intent_id) FROM trellis.node_membership m
         WHERE m.graph_id = n.graph_id AND m.node_id = n.node_id AND m.role = 'consumer'), '{}')::uuid[] AS consumers
FROM trellis.node n
JOIN trellis.graph g ON g.id = n.graph_id
JOIN trellis.node_status s ON s.graph_id = n.graph_id AND s.node_id = n.node_id
WHERE upper_inf(n.version)
  AND (sqlc.narg(node_id)::uuid IS NULL OR n.node_id = sqlc.narg(node_id)::uuid)
  AND (sqlc.narg(provider)::text IS NULL OR n.provider = sqlc.narg(provider)::text)
  AND (sqlc.narg(type)::text IS NULL OR n.type = sqlc.narg(type)::text)
  AND (sqlc.narg(phase)::text IS NULL OR s.phase = sqlc.narg(phase)::text)
  AND n.dimensions @> CAST(@dimensions AS jsonb)
  AND (sqlc.narg(definition)::text IS NULL OR sqlc.narg(team)::text IS NOT NULL OR EXISTS (
        SELECT 1 FROM trellis.node_membership m JOIN trellis.intents i ON i.id = m.intent_id
        WHERE m.graph_id = n.graph_id AND m.node_id = n.node_id AND i.definition = sqlc.narg(definition)::text))
  AND (sqlc.narg(team)::text IS NULL OR EXISTS (
        SELECT 1 FROM trellis.node_membership m JOIN trellis.intents i ON i.id = m.intent_id
        WHERE m.graph_id = n.graph_id AND m.node_id = n.node_id AND i.team = sqlc.narg(team)::text
          AND (sqlc.narg(definition)::text IS NULL OR i.definition = sqlc.narg(definition)::text)))
  AND (sqlc.narg(after)::uuid IS NULL OR n.node_id > sqlc.narg(after)::uuid)
ORDER BY n.node_id
LIMIT @max_rows;

-- name: GetGraph :one
SELECT id, graph_type, current_version FROM trellis.graph WHERE graph_type = $1;

-- name: GraphNodes :many
-- The live nodes of one graph, with their phase and owner.
SELECT n.node_id, n.provider, n.type, n.kind, COALESCE(s.phase, 'pending') AS phase,
       (SELECT m.intent_id FROM trellis.node_membership m
         WHERE m.graph_id = n.graph_id AND m.node_id = n.node_id AND m.role = 'owner') AS owner,
       (SELECT count(*) FROM trellis.node_membership m
         WHERE m.graph_id = n.graph_id AND m.node_id = n.node_id)::integer AS members
FROM trellis.node n
LEFT JOIN trellis.node_status s ON s.graph_id = n.graph_id AND s.node_id = n.node_id
WHERE n.graph_id = $1 AND upper_inf(n.version)
ORDER BY n.node_id;

-- name: GraphEdges :many
SELECT from_node_id, to_node_id
FROM trellis.edge
WHERE graph_id = $1 AND upper_inf(version)
ORDER BY from_node_id, to_node_id;
