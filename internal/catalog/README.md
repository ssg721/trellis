# catalog

Publishes template versions into the catalog, the `intent_definitions` table. It has one job, `Publish`, and it protects one promise: **a published version never changes.**

Users pick an intent type and a version from this catalog. If a version could change after people used it, their intents would mean something different from what they asked for.

## How it is used

`trellis-template load` checks a template file with `core.LoadTemplate`, then hands the result to `catalog.Publish`. It runs in CI and deploys, never for users.

## What `Publish` does

It takes every version of **one** template and writes them in one transaction.

| Situation | Result |
|---|---|
| The version is new | Inserted: `published`. |
| It exists and the content hash matches, and the status is the same | `unchanged`. |
| It exists and the content hash matches, and the status moved forward | Status updated: `status changed`. |
| It exists but the content differs | Refused: `ErrChanged`. Publish a new version instead. |
| A stored version is missing from the file | Refused. Mark it `retired` instead of removing it. |

If any version is refused, **nothing is written.** The first refusal stops the whole publish.

Status moves one way only: `active`, then `deprecated`, then `retired`. The database enforces that with a trigger, and `Publish` passes its message back.

## Why a content hash

The hash covers a version's contract and its implementation, not its status or owners. Same hash means same promise. Publishing the same file twice is safe: every version comes back `unchanged`.

## Works with

`core` (the `Published` rows it stores) and `store` (the SQL). The `api` package reads the same table to serve the catalog.
