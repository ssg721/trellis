# compiler

Turns intents into graph versions. When an intent is created, changed or deleted, the compiler works out which resources it needs, compares them with what the graph already holds, and writes the difference.

It never touches the cloud. The [reconciler](../reconciler/README.md) does that.

## Who calls it

| Caller | How |
|---|---|
| `trellis-compiler` | Polls Postgres on a timer (`Run`, then `Tick`, then `Compile` for each due intent). |
| `trellis-api` | Inside each write request (`Commit`, then `Hold` if the plan has a problem). |

Both run the same code. That is why the API can refuse a request that conflicts with another intent straight away, instead of accepting it and failing later.

## Four questions

`plan`, in `pipeline.go`, answers them in order:

| Question | Answered by | File |
|---|---|---|
| 1. What does the user want? | `wanted`: the intent type's resources | `pipeline.go` |
| 2. In which environment? | `environment`: a target for each role | `environment.go` |
| 3. What is there already? | `current`: nodes to reuse or share | `current.go` |
| 4. So what must change? | [`plan.Diff`](plan/README.md) | `plan/` |

`save` then writes the change. `compiler.go` holds the entry points, `handover.go` finds new owners for shared nodes, and `cache.go` holds what never changes.

## Steps of one compile

An intent is due when its `generation` is ahead of its `compiled_generation` and it is not being held.

0. **Compile the intent type.** Work out what the intent wants. A template that names no compiler uses its listed resources as written (`DefaultCompiler`). A template that names one (`compiler: s3-buckets@1`) runs that compiler's steps, `Validate`, `Resources` and `Outputs`, each the owner's override or the default's, and `core.Expand` checks the result as if it were a published template. See [intenttype](intenttype/README.md).
1. **Resolve.** For each role, ask a [resolver](resolver/README.md) for a concrete target (an account and a region, for example). A role that already has a target keeps it: targets are frozen on the intent the first time, so a remap only affects new intents. Placement vars go to the resolver unread.
2. **Check the allowlist.** If the team has rows in `team_targets`, each target must contain one of them. A team with no rows is not restricted. Otherwise the compile fails with `TARGET_NOT_ALLOWED`.
3. **Render.** `core.Render` builds the resources. A deleted intent renders nothing, so the plan closes everything it had.
4. **Read the graph.** Load the intent's own nodes and edges. Then, in one query for all its shared resources, look for live nodes with the same identities that it could join.
   If the intent leaves a shared node that others still use, find who owns it next: the first to join that can ([plan](plan/README.md#when-an-owner-leaves) says who can).
5. **Plan.** `plan.Diff` returns only the difference.
6. **Commit.** If nothing changed, only the compiled generation is recorded and no graph row is touched. Otherwise one call to `apply_change` writes everything at once. Either way, the intent's output expressions for this generation are saved in `intents.compiled_outputs`, for the reconciler.

Slow work, such as resolvers, happens before any lock. The graph row is locked only inside `apply_change`, or, when a plan has to be made again, just before the graph is read.

## Round trips

A compile asks Postgres for the same things however big the intent is:

| # | Query | Why |
|---|---|---|
| 1 | `GetIntent` | the spec to compile |
| 2 | `TeamTargets` | the allowlist |
| 3 | `LiveNodesForIntent` | the nodes it has |
| 4 | `LiveEdgesForIntent` | the edges it has |
| 5 | `LiveNodesByIdentity` | nodes its shared resources could join, all in one query; skipped with none |
| 6 | `ApplyChange` or `MarkCompiled` | the commit |

Two reads happen once per process, then come from memory: a published template version (`GetDefinitionVersion`; Postgres refuses any change to one) and a graph's id (`GetGraphByType`; a graph is never deleted). The template is kept as JSON and parsed on each compile, so no compile can change another's copy. A graph id is cached only once read back as an existing row, never straight after this compile made it: in the API that row may still roll back.

An owner that leaves a shared node to others asks a few more, for each consumer it looks at until one can take over. That is rare.

`TestCompileRoundTrips` records every query of a compile and checks this list, with one shared resource and with three.

## When something goes wrong

A problem the compiler understands is a `CompileError` with a class. It is saved on the intent and the generation is *held*: the compiler skips it until the hold ends.

| Class | Intent becomes | Held for |
|---|---|---|
| `invalid` | `failed` | until the next change to the spec |
| `action_required` | `blocked` | 30 minutes, or until `POST /v1/intents/{id}/retries` |
| `transient` | `pending` | 5 seconds |

Error details name vars or request fields, not resources. An intent that is being deleted stays `deleting`, whatever the class.

If the graph moves while the compile is planned (another intent joined, left or took over a shared node), the plan is stale. That is not the intent's fault, so nothing is held and the plan is made again. The compiler waits for the next tick. The API plans a second time with the graph locked (`CommitLocked`), where nothing can move. It also does so before it refuses with `RESOURCE_IN_USE`, as the last user may just have left.

## The main functions

| Function | Does |
|---|---|
| `Run`, `Tick` | Poll for due intents, up to 50 at a time. |
| `Compile` | Compile one intent and hold it if it has a classified error. Used by `trellis-compiler`. |
| `Commit` | Compile one intent inside a transaction the caller gives. Holds nothing and returns the error. Used by the API. |
| `CommitLocked` | `Commit`, with the graph locked before it is read. For a second attempt. |
| `Hold` | Record a compile error on an intent, as `Compile` would. Used by the API. |

## Works with

`core` (render), `plan` (what must change), `intenttype` (compilers, built on `DefaultCompiler`), `resolver` (targets), `store` (SQL). The API reaches it through a small interface, `api.Compiler`, with `Commit`, `CommitLocked` and `Hold`.
