# testdb

A fresh Postgres database for each test. It exists so database tests never share data and never need cleaning up by hand.

## How to use it

```go
func TestSomething(t *testing.T) {
    dbURL, pool := testdb.New(t)
    // use pool, or hand dbURL to a program under test
}
```

## What `New` does

1. Reads `TRELLIS_TEST_DB_URL`. If it is not set, the test is **skipped**, not failed.
2. Connects there and creates an empty database named `trellis_test_<random>`.
3. Applies the real schema, `sql/schema.sql` and `sql/apply_change.sql`. These are the same files sqlc reads, so tests run against the real tables, triggers and functions.
4. Returns the database's URL and a connection pool.
5. When the test ends, closes the pool and drops the database.

## Setup

`TRELLIS_TEST_DB_URL` must point at a Postgres where the user may create databases, for example:

```
TRELLIS_TEST_DB_URL=postgres://trellis:trellis@localhost:5432/postgres?sslmode=disable
```

## Works with

Used by the tests in `internal/api` and `cmd/trellis-db`, and by the end-to-end tests in `test/e2e/`. Run them with `make test` and `make e2e`.
