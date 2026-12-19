-- Queries on trellis.intent_definitions: the catalog of published versions.

-- name: GetDefinitionVersion :one
SELECT name, version, status, contract, template, content_hash, created_at
FROM trellis.intent_definitions
WHERE name = $1 AND version = $2;

-- name: GetLatestActiveVersion :one
-- The version a request without one gets.
SELECT name, version, status, contract, template, content_hash, created_at
FROM trellis.intent_definitions
WHERE name = $1 AND status = 'active'
ORDER BY version DESC
LIMIT 1;

-- name: ListDefinitionVersions :many
-- The catalog: every published version, by name, newest first.
SELECT name, version, status
FROM trellis.intent_definitions
ORDER BY name, version DESC;

-- name: DefinitionExists :one
SELECT EXISTS (SELECT 1 FROM trellis.intent_definitions WHERE name = $1);

-- name: LockDefinitionVersions :many
-- Every published version of one intent type, locked while a publish runs.
SELECT name, version, status, content_hash
FROM trellis.intent_definitions
WHERE name = $1
ORDER BY version
FOR UPDATE;

-- name: InsertDefinitionVersion :exec
INSERT INTO trellis.intent_definitions (name, version, status, contract, template, content_hash)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: SetDefinitionStatus :exec
-- The database refuses a status that moves backwards.
UPDATE trellis.intent_definitions
SET status = $3
WHERE name = $1 AND version = $2;
