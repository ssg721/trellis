// Package sqlschema embeds the database schema, so tests and tools apply
// exactly the file that sqlc reads.
package sqlschema

import _ "embed"

// Schema is sql/schema.sql.
//
//go:embed schema.sql
var Schema string

// IdempotencyUpgrade preserves existing intents while adding the uniqueness index.
//
//go:embed idempotency.sql
var IdempotencyUpgrade string
