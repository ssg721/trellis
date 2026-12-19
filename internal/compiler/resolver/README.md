# resolver

Turns a *placement* into a concrete *target*. A placement is business language: "payments, in environment prod-1". A target is cloud language: "account 111111111111, region us-east-1".

The core of Trellis never learns what a placement means. Only a resolver does. That keeps org rules out of the engine.

## What it does

- Defines the `Resolver` interface: give it a request, get a target.
- Provides three resolvers: `Static`, `Direct` and `Mapping`.
- Provides a `Registry` that finds a resolver by name, and `FromEnv` that builds the registry every program uses.
- Defines classified errors, so a missing mapping is not confused with a bad request.

## What goes in and out

| In (`Request`) | |
|---|---|
| `Role` | The role being placed, such as `app` or `dns`. |
| `Provider` | Which cloud adapter the role uses. |
| `ResourceTypes` | The resource types the role holds. |
| `Placement` | The placement vars, with that role's overrides applied. |

| Out (`Result`) | |
|---|---|
| `Target` | The concrete target. |
| `Version` | Which resolver and which data version made it. |

A resolver must give the same answer for the same request and data, and change nothing.

## The three resolvers

**`Static`** gives every role the same target. Templates that import no placement fragment use it. In development it is `account 000000000000, region local`.

**`Direct`** uses the placement vars as the target, as they are. The fragment `aws/account@1` uses it: callers name the AWS account and region themselves. It is named `trellis/direct@1`.

**`Mapping`** reads the table `TRELLIS_PLACEMENT_MAP` names. It is the resolver named `org/placement-resolver@1`. Each rule has three parts:

```yaml
rules:
  - match: { environment: env-fake-1, domain: payments }
    provider: fake
    target: { account: "111111111111", region: local-1 }
  - match: { environment: env-fake-1, domain: payments, role: dns }
    provider: fake
    target: { account: "222222222222", region: global }
```

To resolve a role, `Mapping` finds every rule for the same provider whose `match` fits, and takes the **most specific** one (the one with the most keys). In the example, the `app` role matches only the first rule. The `dns` role matches both, and the second wins.

| Result | Class |
|---|---|
| No rule matches | `PLACEMENT_NOT_MAPPED`, `action_required` |
| Two equally specific rules match | `PLACEMENT_AMBIGUOUS`, `invalid` |
| A placement var isn't a string | `PLACEMENT_INVALID`, `invalid` |
| The file can't be read, or is not a valid mapping | `RESOLVER_UNAVAILABLE`, `transient` |

The file is read again when its size or modified time changes, so a remap needs no restart. If the file disappears later, the last good table keeps serving. A bad file at startup is an error.

A remap only affects new intents. Targets already resolved are frozen on their intents.

## Finding a resolver

A template names its resolver in the placement fragment it imports. `Registry.Get(name)` returns it, or `RESOLVER_MISSING` if none is configured. The empty name is `Static`.

`FromEnv` always registers `Static` and `Direct`. If `TRELLIS_PLACEMENT_MAP` points at a mapping file, it also registers `org/placement-resolver@1`.

## Works with

`compiler` calls resolvers before it takes any lock. `trellis-api` and `trellis-compiler` build their registry with `FromEnv`, so both see the same targets.
