# plan

Works out what must change in the graph to give one intent the resources it wants. Pure: no database, no cloud. It imports only `core`, and `TestRulesArePure` checks that.

```go
change, err := plan.Diff(current, wanted, newID)
```

`current` is what the graph holds for the intent, plus other intents' nodes it could share. `wanted` is what `core.Render` made. `change` is what `apply_change` writes.

## Each wanted resource gets a node

| Decision | When | Result |
|---|---|---|
| `reuse` | The intent already owns a node with this identity | Keep it, or open a new version if its settings changed |
| `share` | Another intent owns a node with this identity | Join it as a *consumer*. Never write it |
| `create` | Nobody has it | A new node, owned by this intent |

Identity is the resource's key plus its target, so compiling again finds the same node instead of making another.

## The steps of `Diff`

| Step | Does | File |
|---|---|---|
| `decide` | Picks `reuse`, `share` or `create` for each resource | `diff.go` |
| `setDesired` | Fills in each node's desired state, with references bound to node ids | `diff.go` |
| `checkSharing` | A consumer must want exactly what the owner has | `sharing.go` |
| `openWanted` | Opens the nodes to create or update | `diff.go` |
| `closeUnused` | Closes the nodes no longer wanted | `diff.go` |
| `linkDependencies` | Builds the DAG: an edge from each node to the ones it needs | `diff.go` |
| `recordMembership` | Lists which node backs each resource, as owner or consumer | `diff.go` |

## What comes out

| Situation | Result |
|---|---|
| Same identity, same settings | Nothing changes. |
| Same identity, new settings | Close the node and open a new version of it. It keeps its `node_id`. |
| New identity | A new node. |
| The template no longer has the resource | Close the node. |
| A shared resource already exists | The intent joins it as a *consumer*. No new node. |
| A consumer's settings differ from the owner's | Refused: `SHARED_RESOURCE_CONFLICT`. The owner's settings win. |
| An owner drops or re-keys a node others use | Refused: `RESOURCE_IN_USE`. |
| A dependency between resources | One edge from the dependent node to the node it needs. |

An unchanged intent gives an empty change.

## Works with

`compiler` reads the graph, calls `Diff` and saves the change. The types it passes are in `plan.go`.
