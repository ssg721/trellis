# reconciler

Makes the cloud match the graph. The compiler says what should exist. The reconciler calls the providers until it does, then reports back on each intent.

It keeps no state of its own. All progress is in Postgres (`node_status`). If it crashes, it starts again, finds the nodes still due, and calls them again. That is safe because providers are idempotent.

## One round (`Tick`)

`trellis-reconciler` runs a round every second.

| Step | What happens |
|---|---|
| 1. Refresh | Read `ready` nodes not checked for 5 minutes (`RefreshEvery`). This catches changes made outside Trellis. |
| 2. Mark stale | If a node used another node's output and that output changed, send it back to `pending`. |
| 3. Dispatch | Call the provider for every due node. |
| 4. Delete | Call the provider to delete every closed node that is due. |
| 5. Roll up | Work out each intent's status, errors and outputs. |
| 6. Finish deletes | Mark an intent deleted once all its resources are gone. |

## Dispatching a node

A node is due when it is `pending` or `blocked`, its retry time has come, and **every node it depends on is ready and applied**. This gives the order: dependencies first.

1. Build the request. No external id yet means `create`, and the node is marked as started first. Otherwise it means `update`.
2. Fill the references in the properties and tags from the outputs of the nodes they point at. Remember which values were used.
3. Call `Apply`.
4. Save the outcome. "In progress" means ask again in 5 seconds with the same token. It isn't a failure. Success saves the external id and outputs. Failure moves the node by the rules in `core.NextPhase`.

If a newer compile came in meanwhile, the node stays pending and is applied again.

**A create is finished before anything else**. If its answer was lost, or it is still going on, the same create is repeated with the same token, even if the intent has changed or is being deleted. Otherwise a resource could be left in the cloud with nobody knowing.

**A repeated call sends what it was first sent with** (`node_status.open_call`). If an output it uses changed meanwhile, that change is applied afterwards, on its own.

## Looking things up

A `lookup` node already exists in the cloud. The reconciler calls `Lookup`, never `Apply` or `Delete`. Nothing found means `blocked`, and the nodes that need it wait.

It looks again with every refresh. If other resources match now, the nodes that use them are applied again. If nothing matches any more, it logs that and leaves everything as it is.

## Deleting

A lookup is only forgotten, never deleted.


A node is deleted only when nothing that depends on it still exists, so deletion runs in reverse dependency order. A failed delete stays `deleting` and is retried. It is never marked `failed`, because no new spec could fix it.

## Rolling up an intent

Status comes from the worst node:

| If any node is… | The intent is |
|---|---|
| `failed` | `failed` |
| `blocked` (and none failed) | `blocked` |
| not ready or not yet applied | `pending` |
| all ready and applied | `ready` |

Errors show the class, code and message, never a resource name. When all nodes are ready, outputs are built from the expressions the compile saved (`intents.compiled_outputs`) and the intent's `realized_generation` catches up. The reconciler never runs an intent type's compiler.

## Keeping the cloud honest

- **Setting changed by hand.** A setting the template makes is no longer what it was after the last apply, so the node is applied again and it is put back.
- **Output changed outside Trellis.** The new output is saved. Nodes that used the old value are applied again, and the intents that use the node show `pending` until then.
- **Resource gone from the cloud.** `Read` says not found, or an update does, so the node goes back to `pending` and is created again.
- **Read fails.** The node stays `ready` and waits before the next read, so an outage isn't hit on every tick.

## How it runs calls

Each provider call runs in the background, so a slow call doesn't hold up others. A node never has two calls at once, and at most 16 calls run at the same time. On shutdown, the reconciler waits for calls in flight.

## Works with

[`provider`](../../provider/README.md) (the calls), `core` (references, state machine, outputs), `store` (SQL). `cmd/trellis-reconciler` gives it the providers by name. It can't tell one that is built in from one that runs as its own program.
