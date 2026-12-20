# core

**The rules of Trellis.** Give it data, and it gives you an answer or a clear error.

`core` never touches a database, a network or a file. So every rule can be tested in milliseconds, and the API, the compiler and the reconciler all follow the same ones.

## What it does

| When | `core` answers | Main functions |
|---|---|---|
| A template is published | Is it valid? What may callers send? | `LoadTemplate` |
| A request arrives | Are the vars right? What exactly do we store? | `Validate`, `Prepare` |
| A Go compiler made resources | Do they follow the template rules? | `Expand` |
| An intent is compiled | What does each resource look like, and what identifies it? | `Render` |
| A resource is about to be applied | What are the real values of its references? | `FillRefs` |
| A cloud call returns | What happens to the resource now, and when do we try again? | `NextPhase`, `RetryInPlace` |

It doesn't decide where resources go ([`resolver`](../compiler/resolver/README.md)), what to create or share ([`plan`](../compiler/plan/README.md)), or how to call a cloud ([`provider`](../../provider/README.md)).

## Follow one template through

A template with a bucket, and a policy that needs the bucket's ARN:

```yaml
vars:
  name: { type: string }
  days: { type: integer, minimum: 1, default: 30 }
resources:
  bucket:
    type: AWS::S3::Bucket
    properties: { BucketName: "${vars.name}-${resolved.default.region}", Days: "${vars.days}" }
  policy:
    type: AWS::S3::BucketPolicy
    properties: { Bucket: "${bucket.Arn}" }
```

**1. Publish: check the template.** `LoadTemplate` reports every problem at once, not just the first:

```
bad.yaml: 3 problem(s):
  - versions.1.resources.bucket.properties.A: ${vars.nme}: unknown var "nme"
  - versions.1.resources.policy.type: is required
  - versions.1.resources.policy.properties.B: ${buckt.Arn}: unknown namespace or resource "buckt" (namespaces: vars, resolved)
```

A good version gets a *contract* (the JSON Schema of its vars and outputs) and a hash, so a published version can't change unnoticed.

**2. Request: check the vars, and store one form.** `Validate` names each bad var: `vars.days`, `minimum: got 0, want 1`. `Prepare` then fills in defaults and writes numbers one way. These three requests mean the same, so they're stored as the same bytes, and Postgres sees one request:

| Vars sent | Vars stored |
|---|---|
| `{"name": "logs", "days": 3e1}` | `{"days":30,"name":"logs"}` |
| `{"days": 30.0, "name": "logs"}` | `{"days":30,"name":"logs"}` |
| `{"name": "logs"}` | `{"days":30,"name":"logs"}` |

**3. Compile: fill in what is known.** `Render` gives each resource its values, its dependencies and its identity:

| | bucket | policy |
|---|---|---|
| Properties | `{"BucketName": "logs-eu-west-1", "Days": 30}` | `{"Bucket": {"$ref": "bucket.Arn"}}` |
| Depends on | nothing | `bucket` |
| Identity | this intent + `bucket` + its account and region | this intent + `policy` + its account and region |

The ARN isn't known yet, because the bucket may not exist. It stays as a `$ref`.

**Identity** is what lets Trellis find the same resource again instead of making another. A shared resource uses its share key in place of the intent, so different teams arrive at the same identity.

**4. Apply: fill in the rest.** Once the bucket exists, the reference becomes its real value:

```
{"$ref": "bucket.Arn"}                     Render
{"$ref": {"node": "n1", "output": "Arn"}}  BindRefs, called by plan
"arn:aws:s3:::logs-eu-west-1"              FillRefs, called by the reconciler
```

**5. After the cloud call: decide what's next.**

| Outcome | The resource becomes | Tried again |
|---|---|---|
| `ok` | `ready` | not needed |
| `transient`, such as throttling | `pending` | after 1 second, doubling up to 5 minutes |
| `action_required`, such as a quota | `blocked` | after 30 minutes, or on `POST /v1/intents/{id}/retries` |
| `invalid`, such as a bad setting | `failed` | only after a new spec |

A failed delete or read is different: the resource stays `deleting` or `ready`, because a new spec can't fix it. `RetryInPlace` gives the wait.

## The files

| File | Holds |
|---|---|
| `template.go`, `fragment.go` | Reading and checking templates, and the shared pieces they import |
| `contract.go` | What callers may send, and checking it |
| `prepare.go`, `number.go` | One stored form per request. A request's numbers never pass through floating point, so no digit is lost |
| `expand.go` | Checking what a template's Go compiler made |
| `render.go` | Turning a template into resources, and filling in an intent's outputs |
| `expr.go`, `refs.go` | Finding `${…}`, then binding and filling references |
| `state.go` | What happens after a cloud call |
| `idempotency.go` | One token per cloud call, so repeating it is safe |
| `errors.go` | `CompileError`, shown to the user, and `ErrGraphChanged`, which means plan again |

## Rules for changing it

1. **Keep it pure.** No database, network, files or other Trellis packages. `TestRulesArePure` checks the imports.
2. **Add a test with every rule.** None needs a database or a cloud.
3. **Errors shown to callers name vars, never resources.** Only template owners see resource names.
4. **Never read a request's number as a `float64`.** It loses digits.

For the template format, see [a template in use](../../templates/interface-endpoint.yaml).

Effective tags on managed resources are also stored as query dimensions during rendering, after tag defaults and resource overrides are applied. Explicit resource dimensions override matching tag keys. Lookups do not receive tag dimensions. Query keys preserve tag names (for example `endpointType`, not the input var `endpoint_type`). This does not change which vars are marked as intent dimensions.
