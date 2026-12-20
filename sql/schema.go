// Package sqlschema embeds the database schema, so tests and tools apply
// exactly the files that sqlc reads.
package sqlschema

import _ "embed"

//go:embed schema.sql
var tables string

// Functions is sql/apply_change.sql. It replaces what is there, so it also
// upgrades a database that has an older version.
//
//go:embed apply_change.sql
var Functions string

// Schema is everything an empty database needs.
var Schema = tables + Functions

// IdempotencyUpgrade preserves existing intents while adding the uniqueness index.
//
//go:embed idempotency.sql
var IdempotencyUpgrade string
