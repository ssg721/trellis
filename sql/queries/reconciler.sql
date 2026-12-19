-- Queries the reconciler uses.

-- name: DueNodes :many
-- Nodes that need work now, with their live desired state.
SELECT s.graph_id, s.node_id, s.desired_version, s.observed_version, s.started_version, s.call_number,
       s.open_call, s.external_id, s.attempts, n.provider, n.type, n.kind, n.target, n.properties, n.tags
FROM trellis.node_status s
JOIN trellis.node n
  ON n.graph_id = s.graph_id AND n.node_id = s.node_id AND upper_inf(n.version)
WHERE s.phase IN ('pending', 'blocked') AND s.next_attempt_at <= now()
  -- Only once every node it depends on is applied.
  AND NOT EXISTS (
      SELECT 1
      FROM trellis.edge e
      LEFT JOIN trellis.node_status d ON d.graph_id = e.graph_id AND d.node_id = e.to_node_id
      WHERE e.graph_id = s.graph_id AND e.from_node_id = s.node_id AND upper_inf(e.version)
        AND (d.phase IS DISTINCT FROM 'ready' OR d.observed_version IS DISTINCT FROM d.desired_version))
ORDER BY s.next_attempt_at
LIMIT $1;

-- name: NodeAt :one
-- A node as it was at one graph version.
SELECT properties, tags
FROM trellis.node
WHERE graph_id = @graph_id AND node_id = @node_id AND version @> CAST(@at_version AS integer);

-- name: MarkStarted :execrows
-- Written before a create is asked for: whatever happens next, the node
-- knows that a resource may exist.
UPDATE trellis.node_status
SET started_version = @desired_version, open_call = CAST(@open_call AS jsonb), updated_at = now()
WHERE graph_id = @graph_id AND node_id = @node_id AND desired_version = @desired_version
  AND phase IN ('pending', 'blocked') AND started_version IS NULL;

-- name: RecordSuccess :execrows
-- @version was applied. If the node wants another version by now, or is being
-- deleted, it stays due, and knows what exists.
UPDATE trellis.node_status
SET phase = CASE WHEN desired_version = @version THEN 'ready' ELSE phase END,
    observed_version = @version, external_id = @external_id,
    outputs = CAST(@outputs AS jsonb), inputs = CAST(@inputs AS jsonb),
    started_version = NULL, call_number = call_number + 1,
    error_class = NULL, last_error = NULL, attempts = 0, next_attempt_at = now(),
    observed_at = now(), updated_at = now()
WHERE graph_id = @graph_id AND node_id = @node_id
  AND (desired_version = @version OR started_version = @version);

-- name: RecordFailure :execrows
-- @settled: the provider answered for certain, so nothing is under way.
UPDATE trellis.node_status
SET phase = @phase, error_class = @error_class, last_error = CAST(@last_error AS jsonb),
    started_version = CASE WHEN CAST(@settled AS boolean) THEN NULL ELSE started_version END,
    call_number = call_number + CASE WHEN CAST(@settled AS boolean) THEN 1 ELSE 0 END,
    attempts = @attempts, next_attempt_at = @next_attempt_at, updated_at = now()
WHERE graph_id = @graph_id AND node_id = @node_id AND desired_version = @desired_version;

-- name: RecordLeftBehind :execrows
-- A failed create left its resource behind.
UPDATE trellis.node_status
SET external_id = @external_id, updated_at = now()
WHERE graph_id = @graph_id AND node_id = @node_id AND external_id IS NULL;

-- name: SettleStarted :execrows
-- A create for an older version failed for certain. Its error no longer
-- matters: go on with what the node wants now.
UPDATE trellis.node_status
SET started_version = NULL, call_number = call_number + 1,
    external_id = coalesce(sqlc.narg(external_id), external_id),
    attempts = 0, next_attempt_at = now(), updated_at = now()
WHERE graph_id = @graph_id AND node_id = @node_id AND started_version = @version;

-- name: RecordInProgress :execrows
-- The provider started the work and hasn't finished: ask again later, with
-- the same request. Not a failure, so no attempt is counted.
UPDATE trellis.node_status
SET phase = CASE WHEN phase = 'blocked' THEN 'pending' ELSE phase END,
    error_class = NULL, last_error = NULL,
    open_call = coalesce(CAST(sqlc.narg(open_call) AS jsonb), open_call),
    next_attempt_at = @next_attempt_at, updated_at = now()
WHERE graph_id = @graph_id AND node_id = @node_id AND desired_version = @desired_version;

-- name: IntentsToRealize :many
-- Intents whose compiled spec isn't fully realised yet, or that are being
-- applied again because an output they depend on changed.
SELECT id, definition, version, vars, compiled_outputs, compiled_generation, status
FROM trellis.intents
WHERE (compiled_generation > realized_generation OR status <> 'ready')
  AND compiled_generation > 0 AND deleted_at IS NULL AND delete_requested_at IS NULL
  -- A held compile owns the status until a compile succeeds.
  AND compile_held_generation IS DISTINCT FROM generation
ORDER BY updated_at
LIMIT $1;

-- name: IntentNodeStatus :many
SELECT m.resource_name, s.phase, s.desired_version, s.observed_version, s.outputs,
       s.error_class, s.last_error
FROM trellis.node_membership m
JOIN trellis.node_status s ON s.graph_id = m.graph_id AND s.node_id = m.node_id
WHERE m.intent_id = $1
ORDER BY m.resource_name;

-- name: SetIntentRealized :execrows
-- Every node is applied: the intent is ready, with its outputs.
UPDATE trellis.intents
SET realized_generation = @generation, outputs = CAST(@outputs AS jsonb),
    status = 'ready', errors = '[]', updated_at = now()
WHERE id = @id AND compiled_generation = @generation
  AND (realized_generation < @generation OR status <> 'ready'
       OR outputs IS DISTINCT FROM CAST(@outputs AS jsonb));

-- name: SetIntentStatus :execrows
-- Not ready yet: the status, and the errors of its nodes.
UPDATE trellis.intents
SET status = @status, errors = CAST(@errors AS jsonb), updated_at = now()
WHERE id = @id AND deleted_at IS NULL
  AND (status <> @status OR errors <> CAST(@errors AS jsonb));

-- name: NodeOutputs :many
-- The outputs of the nodes a call refers to.
SELECT node_id, outputs
FROM trellis.node_status
WHERE graph_id = @graph_id AND node_id = ANY(@node_ids::uuid[]);

-- name: RefreshDue :many
-- Ready nodes not observed since @observed_before, to read again. A node
-- whose last read failed waits until next_attempt_at.
SELECT s.graph_id, s.node_id, s.desired_version, s.call_number, s.external_id, s.outputs, s.attempts,
       n.provider, n.type, n.kind, n.target,
       CAST(ARRAY(SELECT jsonb_object_keys(n.properties)) AS text[]) AS settings
FROM trellis.node_status s
JOIN trellis.node n
  ON n.graph_id = s.graph_id AND n.node_id = s.node_id AND upper_inf(n.version)
WHERE s.phase = 'ready' AND (s.observed_at IS NULL OR s.observed_at < @observed_before)
  AND s.next_attempt_at <= now()
ORDER BY s.observed_at NULLS FIRST
LIMIT @max_rows;

-- name: RecordRead :execrows
-- What a read found. Only while the node is still ready at that version. A
-- lookup may have found other resources than before, so its id is kept too.
UPDATE trellis.node_status
SET outputs = CAST(@outputs AS jsonb), external_id = coalesce(nullif(CAST(@external_id AS text), ''), external_id), attempts = 0, observed_at = now(), updated_at = now()
WHERE graph_id = @graph_id AND node_id = @node_id AND desired_version = @desired_version
  AND phase = 'ready';

-- name: RecordReadFailure :execrows
-- A read failed: the node stays ready, and is read again after a wait. Not
-- shown as an error: the resource itself is applied.
UPDATE trellis.node_status
SET attempts = @attempts, next_attempt_at = @next_attempt_at, updated_at = now()
WHERE graph_id = @graph_id AND node_id = @node_id AND desired_version = @desired_version
  AND phase = 'ready';

-- name: MarkNodePending :execrows
-- The resource is gone from the cloud: forget it, and make it again.
UPDATE trellis.node_status
SET phase = 'pending', observed_version = NULL, external_id = NULL, attempts = 0,
    call_number = call_number + 1, next_attempt_at = now(), updated_at = now()
WHERE graph_id = @graph_id AND node_id = @node_id AND desired_version = @desired_version
  AND phase <> 'deleting';

-- name: MarkDrifted :execrows
-- Somebody changed a setting Trellis made: apply the node again.
UPDATE trellis.node_status
SET phase = 'pending', attempts = 0, next_attempt_at = now(), updated_at = now()
WHERE graph_id = @graph_id AND node_id = @node_id AND desired_version = @desired_version
  AND phase = 'ready';

-- name: MarkStaleInputs :many
-- Ready nodes whose dependency outputs changed since they were applied:
-- apply them again. Waits until the dependency itself is ready.
UPDATE trellis.node_status s
SET phase = 'pending', attempts = 0, next_attempt_at = now(), updated_at = now()
WHERE s.phase = 'ready' AND s.inputs <> '{}'::jsonb
  AND EXISTS (
      SELECT 1
      FROM jsonb_each(s.inputs) AS i(key, value)
      JOIN trellis.node_status d
        ON d.graph_id = s.graph_id AND d.node_id = split_part(i.key, '.', 1)::uuid
      WHERE d.phase = 'ready'
        AND (d.outputs -> split_part(i.key, '.', 2)) IS DISTINCT FROM i.value)
RETURNING s.graph_id, s.node_id;

-- name: MarkIntentsPending :execrows
-- Intents with a node being applied again show pending until it is done.
UPDATE trellis.intents i
SET status = 'pending', updated_at = now()
FROM trellis.node_membership m
WHERE m.intent_id = i.id AND m.graph_id = @graph_id AND m.node_id = ANY(@node_ids::uuid[])
  AND i.status = 'ready' AND i.deleted_at IS NULL;

-- name: DueDeletes :many
-- Closed nodes to delete from the cloud, with their last desired state.
-- In reverse dependency order: a node waits while a node that depends on
-- it still exists (a live edge, or the last edge of a node being deleted).
SELECT s.graph_id, s.node_id, s.desired_version, s.started_version, s.call_number,
       s.open_call, s.external_id, s.attempts, n.provider, n.type, n.kind, n.target
FROM trellis.node_status s
JOIN trellis.node n
  ON n.graph_id = s.graph_id AND n.node_id = s.node_id AND upper(n.version) = s.desired_version
WHERE s.phase = 'deleting' AND s.next_attempt_at <= now()
  AND NOT EXISTS (
      SELECT 1
      FROM trellis.edge e
      JOIN trellis.node_status d ON d.graph_id = e.graph_id AND d.node_id = e.from_node_id
      WHERE e.graph_id = s.graph_id AND e.to_node_id = s.node_id
        AND (upper_inf(e.version) OR (d.phase = 'deleting' AND upper(e.version) = d.desired_version)))
ORDER BY s.next_attempt_at
LIMIT $1;

-- name: RemoveNodeStatus :execrows
-- The resource is gone from the cloud: the node has nothing left to track.
DELETE FROM trellis.node_status
WHERE graph_id = @graph_id AND node_id = @node_id AND desired_version = @desired_version
  AND phase = 'deleting';

-- name: RecordDeleteFailure :execrows
-- A delete that failed stays deleting, and is tried again later.
UPDATE trellis.node_status
SET error_class = @error_class, last_error = CAST(@last_error AS jsonb),
    call_number = call_number + CASE WHEN CAST(@settled AS boolean) THEN 1 ELSE 0 END,
    attempts = @attempts, next_attempt_at = @next_attempt_at, updated_at = now()
WHERE graph_id = @graph_id AND node_id = @node_id AND desired_version = @desired_version
  AND phase = 'deleting';

-- name: DeletingIntents :many
-- Intents whose teardown is compiled: their nodes are being deleted.
SELECT id, generation
FROM trellis.intents
WHERE delete_requested_at IS NOT NULL AND deleted_at IS NULL
  AND compiled_generation = generation
ORDER BY updated_at
LIMIT $1;

-- name: DeletingNodesForIntent :many
-- The intent's nodes not yet deleted from the cloud.
SELECT s.error_class, s.last_error
FROM trellis.node_status s
JOIN trellis.node n
  ON n.graph_id = s.graph_id AND n.node_id = s.node_id AND upper(n.version) = s.desired_version
WHERE n.intent_id = @intent_id AND s.phase = 'deleting';

-- name: FinishDelete :execrows
-- Every resource is gone: the intent is deleted. Its row is kept.
UPDATE trellis.intents
SET deleted_at = now(), realized_generation = @generation, outputs = NULL,
    errors = '[]', updated_at = now()
WHERE id = @id AND compiled_generation = @generation AND deleted_at IS NULL;
