# provider

**A provider is the part that talks to a cloud.** It lives outside the engine: nothing here imports `internal/`, and a test checks that.

```
engine (internal/)                     provider/
reconciler ── one resource at a time ──> fake   a pretend cloud
                                         aws    real AWS
                                         azure  real Azure
```

A provider is told about one resource: its type, where it goes and its properties. It never sees teams, intents, templates or who shares what.

| Folder | Holds |
|---|---|
| `provider.go` | The contract: four calls, the request, the result and the errors |
| [`fake`](fake/README.md) | A pretend cloud, for development and tests |
| [`aws`](aws/README.md) | AWS, through Cloud Control |
| [`azure`](azure/README.md) | Azure, through Azure Resource Manager |
| `httpapi` | The same contract over HTTP, so a provider can be its own program |
| `providertest` | A check that every provider must pass |

## The contract

```go
type Provider interface {
	Apply(ctx, Request) (Result, error)   // create or update
	Read(ctx, Request) (Result, error)    // what exists now, or ErrNotFound
	Delete(ctx, Request) (Result, error)  // already gone counts as done
	Lookup(ctx, Request) (Result, error)  // find what exists; change nothing
}
```

1. **Safe to repeat.** Pass `Token` to the cloud. A call whose answer was lost comes again with the same token and, for a create, `Repeat` set; after a certain answer the token is new.
2. **Answer quickly.** A database takes ten minutes to make. Start it and answer `InProgress`. The same request comes again about every 5 seconds until it's done. It isn't counted as a failure.
3. **Say what kind of error it is.** Users see the code and message, so never name the resource in them.

| Class | Use it for | Trellis then |
|---|---|---|
| `transient` | Throttling, a timeout | Retries by itself |
| `action_required` | A quota, a missing permission | Waits for a person |
| `invalid` | A setting the cloud refuses | Stops until the request changes |

An error with no class counts as `transient`.

4. **Say if you don't know.** If the work may still happen (the answer was lost), set `Unsettled`. The same call then comes again, with the same token and `Repeat` set, before anything else happens to the resource.
5. **Touch only your own.** Tag what you make with `trellis:node_id`, or the nearest name the cloud allows. If something without that tag is in the way, stop.

## Two ways to run one

| | Built in | Its own program (sidecar) |
|---|---|---|
| How | Compiled into `trellis-reconciler` | Served over HTTP next to it |
| Good for | Your laptop: nothing extra to start | Its own memory and CPU limits, cloud credentials and releases |
| Which | The fake, when nothing is set | Any, with `TRELLIS_PROVIDERS=aws=http://127.0.0.1:9100` |
| Used by | `make run` | `make up` (the fake), `make up-aws` (AWS), `make up-azure` (Azure) |

The provider's code is the same either way. If a sidecar is down, its resources wait and the intent shows `PROVIDER_UNREACHABLE`; they carry on when it's back.

Try it with the fake, after `make build db`:

```bash
TRELLIS_FAKE_DB_URL=postgres://localhost:5432/trellis bin/trellis-provider-fake
TRELLIS_PROVIDERS=aws=http://127.0.0.1:9100 TRELLIS_DB_URL=postgres://localhost:5432/trellis bin/trellis-reconciler
```

**The HTTP API:** `POST /v1/apply`, `/v1/read`, `/v1/delete` and `/v1/lookup` take a request and answer with a result, both as JSON. `GET /healthz` answers when it's up.

| Status | Means |
|---|---|
| `200` | A result, which may be in progress |
| `404` with code `NOT_FOUND` | The resource is gone |
| `422` | A classified error |
| anything else | No real answer: try again |

There is **no login**. By default it listens on `127.0.0.1`, so only the same machine or pod can call it. In Docker Compose it listens inside a private network. Don't open it any further.

## Add a provider

1. Make `provider/<cloud>` and implement the four calls.
2. Test it with `providertest.Contract`.
3. Make `cmd/trellis-provider-<cloud>`. `cmd/trellis-provider-aws` is the example: it calls `httpapi.Serve`.
4. Name it in `TRELLIS_PROVIDERS`.

Nothing in `internal/` changes.
