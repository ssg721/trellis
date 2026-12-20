-- Queries on trellis.intents.

-- name: InsertIntent :one
-- Stores a prepared request. Returns no row when a live intent already has
-- the same request hash or the same team and name: the caller then finds out
-- which, without any lock.
INSERT INTO trellis.intents (request, dimensions, idempotency_key)
VALUES (CAST(@request AS jsonb), CAST(@dimensions AS jsonb), CAST(sqlc.narg(idempotency_key) AS jsonb))
ON CONFLICT DO NOTHING
RETURNING *;

-- name: GetLiveIntentByRequest :one
-- The live intent whose stored request is exactly this one. Hashes the same
-- way as the generated column intents.request_hash.
SELECT *
FROM trellis.intents
WHERE request_hash = sha256(CAST(CAST(CAST(@request AS jsonb) AS text) AS bytea))
  AND deleted_at IS NULL;

-- name: GetLiveIntentByTeamName :one
SELECT *
FROM trellis.intents
WHERE team = $1 AND name = $2 AND deleted_at IS NULL;

-- name: GetIntent :one
SELECT *
FROM trellis.intents
WHERE id = $1;

-- name: GetIntentForUpdate :one
-- Locks the intent until the transaction ends, so its generation can't move
-- while a compile of it is committed or held.
SELECT *
FROM trellis.intents
WHERE id = $1
FOR UPDATE;

-- name: RetryBlocked :execrows
-- POST /retries: try the intent's blocked nodes now, not in 30 minutes.
UPDATE trellis.node_status s
SET next_attempt_at = now(), updated_at = now()
FROM trellis.node_membership m
WHERE m.intent_id = @intent_id AND s.graph_id = m.graph_id AND s.node_id = m.node_id
  AND s.phase = 'blocked';

-- name: RetryDeleting :execrows
-- POST /retries on an intent being deleted: try its stuck deletes now.
UPDATE trellis.node_status s
SET next_attempt_at = now(), updated_at = now()
FROM trellis.node n
WHERE n.graph_id = s.graph_id AND n.node_id = s.node_id AND upper(n.version) = s.desired_version
  AND n.intent_id = @intent_id AND s.phase = 'deleting';

-- name: ReplaceIntentSpec :one
-- PUT: the new spec, if the intent is still at the generation the caller
-- read (If-Match). No row back: gone, deleting, or a stale If-Match.
UPDATE trellis.intents
SET request = CAST(@request AS jsonb), dimensions = CAST(@dimensions AS jsonb),
    idempotency_key = CAST(sqlc.narg(idempotency_key) AS jsonb),
    generation = generation + 1, status = 'pending', errors = '[]', updated_at = now()
WHERE id = @id AND generation = @expected_generation
  AND deleted_at IS NULL AND delete_requested_at IS NULL
RETURNING *;

-- name: RequestDelete :one
-- DELETE: from here the compiler closes every node of the intent.
UPDATE trellis.intents
SET delete_requested_at = now(), generation = generation + 1, status = 'deleting',
    errors = '[]', updated_at = now()
WHERE id = @id AND generation = @expected_generation
  AND deleted_at IS NULL AND delete_requested_at IS NULL
RETURNING *;

-- name: ListIntents :many
-- Live intents matching every filter given, in id order, after a cursor.
SELECT *
FROM trellis.intents
WHERE deleted_at IS NULL
  AND (sqlc.narg(definition)::text IS NULL OR definition = sqlc.narg(definition)::text)
  AND (sqlc.narg(team)::text IS NULL OR team = sqlc.narg(team)::text)
  AND (sqlc.narg(statuses)::text[] IS NULL OR (CASE
    WHEN status IN ('pending', 'ready') AND (status = 'pending' OR generation <> compiled_generation OR generation <> realized_generation)
      THEN CASE WHEN compiled_generation < generation THEN 'pending'
                WHEN generation > 1 THEN 'updating' ELSE 'provisioning' END
    ELSE status END) = ANY(sqlc.narg(statuses)::text[]))
  AND dimensions @> CAST(@dimensions AS jsonb)
  AND (sqlc.narg(after)::uuid IS NULL OR id > sqlc.narg(after)::uuid)
ORDER BY id
LIMIT @max_rows;

-- name: ListRecentIntents :many
-- The same filters, last changed first, after a cursor: the place of the
-- previous page's last row.
SELECT *
FROM trellis.intents
WHERE deleted_at IS NULL
  AND (sqlc.narg(definition)::text IS NULL OR definition = sqlc.narg(definition)::text)
  AND (sqlc.narg(team)::text IS NULL OR team = sqlc.narg(team)::text)
  AND (sqlc.narg(statuses)::text[] IS NULL OR (CASE
    WHEN status IN ('pending', 'ready') AND (status = 'pending' OR generation <> compiled_generation OR generation <> realized_generation)
      THEN CASE WHEN compiled_generation < generation THEN 'pending'
                WHEN generation > 1 THEN 'updating' ELSE 'provisioning' END
    ELSE status END) = ANY(sqlc.narg(statuses)::text[]))
  AND dimensions @> CAST(@dimensions AS jsonb)
  AND (sqlc.narg(after_id)::uuid IS NULL
       OR (updated_at, id) < (sqlc.narg(after_updated_at)::timestamptz, sqlc.narg(after_id)::uuid))
ORDER BY updated_at DESC, id DESC
LIMIT @max_rows;

-- name: RetryCompile :execrows
-- POST /retries: try a held compile now. An invalid one (held until 9999)
-- waits for a new spec.
UPDATE trellis.intents
SET compile_held_until = now(), updated_at = now()
WHERE id = @intent_id AND compile_held_until IS NOT NULL
  AND compile_held_until < '9999-01-01'::timestamptz;

-- name: GetLiveIntentByIdempotencyKey :one
SELECT * FROM trellis.intents
WHERE definition = @definition AND idempotency_key = CAST(@idempotency_key AS jsonb)
  AND deleted_at IS NULL;
