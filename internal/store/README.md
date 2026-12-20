# store

The database layer. It holds one typed Go function for every SQL query Trellis runs. Nobody writes this code by hand: [sqlc](https://sqlc.dev) generates it.

## How it is made

```
sql/schema.sql       ─┐
sql/apply_change.sql ─┼─>  sqlc  ─>  internal/store/*.go
sql/queries/*.sql    ─┘
```

- The tables come from `sql/schema.sql`, and the graph commit from `sql/apply_change.sql`.
- Each query is plain SQL in `sql/queries/`, with a name comment such as `-- name: GetIntent :one`.
- `make gen` turns them into Go. The result is committed. `make gen-check` fails if it is out of date.

**Don't edit these files.** To change a query, edit the `.sql` file and run `make gen`.

## How to use it

```go
q := store.New(pool)               // a pool or a transaction: anything with Exec, Query, QueryRow
row, err := q.GetIntent(ctx, id)   // a typed row back
tq := q.WithTx(tx)                 // the same queries inside a transaction
```

## Tables

Each table is a Go struct in `models.go`.

| Table | Holds |
|---|---|
| `intents` | One row per request: the stored request, status, the three generation counters, outputs, frozen targets and errors. |
| `intent_definitions` | Published template versions: contract, compiled template, content hash, status. They never change. |
| `graph` | One row per graph type, with its current version number. |
| `node` | One cloud resource, versioned. Each row says which graph versions it was live in. The open-ended row is the current one. |
| `node_status` | Where the cloud stands for each node: phase, outputs, attempts and next try time. |
| `node_membership` | Which intent uses which node, as `owner` or `consumer`. A node has one owner; when it leaves, a consumer becomes the owner. |
| `edge` | A dependency between two nodes. Versioned like `node`. |
| `team_targets` | The targets each team may use (the allowlist). |

## Query files

| Generated file | From | Mainly used by |
|---|---|---|
| `intents.sql.go` | `intents.sql` | `api`, `compiler` |
| `intent_definitions.sql.go` | `intent_definitions.sql` | `api`, `catalog`, `compiler`, `reconciler` |
| `compiler.sql.go` | `compiler.sql` | `compiler` |
| `reconciler.sql.go` | `reconciler.sql` | `reconciler` |
| `resources.sql.go` | `resources.sql` | `api` (the operator views) |
| `models.go`, `db.go` | the schema | everyone |

## Where the rules are

Not here. This package only runs queries. Business rules live in `core`. The few rules that must hold even when two programs race live in the database itself (`sql/apply_change.sql`, and the constraints in `sql/schema.sql`).
