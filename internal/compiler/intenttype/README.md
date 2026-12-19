# intenttype

The compilers of intent types. A compiler decides what one intent wants: its resources and its outputs.

## The default compiler

[`default_compiler.go`](default_compiler.go) holds `DefaultCompiler`. A compile runs its three steps, in order:

| Step | Does | Default |
|---|---|---|
| `Validate(in) error` | Checks vars beyond what the contract's JSON Schema can say | Checks nothing |
| `Resources(in) (map[string]core.CompiledResource, error)` | The resources this intent wants | A copy of the template's listed resources |
| `Outputs(in, resources) (map[string]any, error)` | The output expressions, given those resources | A copy of the template's listed outputs |

```go
type Input struct {
    Template *core.CompiledTemplate // the published version; shared, never change it
    Vars     map[string]any         // the intent's stored vars: defaults filled, numbers as json.Number
}
```

## Overriding a step

Embed `DefaultCompiler` and define only the steps to replace. The others stay the default's.

```go
// Override one step: a rule across two vars. Resources and outputs stay the template's.
type V1 struct{ intenttype.DefaultCompiler }

func (V1) Validate(in intenttype.Input) error {
    if in.Vars["cdn"] == false && in.Vars["cache_seconds"] != json.Number("0") {
        return intenttype.InvalidVars("cache_seconds needs cdn", "cache_seconds", "cdn")
    }
    return nil
}
```

An override can call the default it replaces, like `super`:

```go
// The CDN only when vars.cdn is set.
func (c V1) Resources(in intenttype.Input) (map[string]core.CompiledResource, error) {
    res, err := c.DefaultCompiler.Resources(in) // the template's listed resources, a copy
    if err != nil {
        return nil, err
    }
    if in.Vars["cdn"] != true {
        delete(res, "cdn")
    }
    return res, nil
}
```

**Why this works in Go.** Go has no virtual methods. The steps are called through the `Compiler` interface (`run` in [`intenttype.go`](intenttype.go)), so each call goes to your method if you defined one, and to the embedded `DefaultCompiler`'s otherwise. `DefaultCompiler`'s methods never call each other, so nothing bypasses your override.

**Embedding is required.** The `Compiler` interface has an unexported method that only `DefaultCompiler` has. A step added later then has a default in your compiler, and your code keeps building.

## Three kinds of intent type

| Template says | Compiler | Steps you override |
|---|---|---|
| `resources:`, `outputs:` (expressions) | none: `DefaultCompiler` | none |
| `resources:`, `outputs:` and `compiler: x@1` | yours, starting from the listed resources | any; usually one |
| `compiler: x@1` and output JSON Schemas, no resources | yours | `Resources` and `Outputs` (the defaults refuse: there is nothing listed) |

The one in use, `interface-endpoint`, is the first kind. [`s3buckets`](../../../test/intents/s3buckets/s3buckets.go), which only the tests use, is the third: it overrides `Resources` (one bucket per entry of `buckets`) and `Outputs`. Register a compiler in [`builtin`](builtin/builtin.go).

A compiler only decides *what*. Everything after it is the same for every type:

```
Validate ─► Resources ─► Outputs ─► core.Expand ─► resolve ─► core.Render ─► plan.Diff ─► apply_change
└──────── yours to override ────┘   (the publish   (where)    (identity,     (sharing,
                                     checks)                   refs)          in-use)
```

## Rules for a compiler

1. **Pure and deterministic.** It runs on every compile of every generation, in the API and in `trellis-compiler`. The same input must give the same result: no clock, randomness, files, network or global state.
2. **Never change `in.Template`.** It is shared by every compile of the version. The default steps return copies, so change those freely.
3. **Refer to vars, don't copy them.** Write `"${vars.log_bucket}"`, not the var's value. The core fills it in, and errors can name the var. Never copy a user's free text into a string: text holding `${…}` would be read as a reference. Values the contract constrains (enums, patterns, numbers) are safe.
4. **Key resources by value.** Name a resource after the entry it comes from (`bucket_invoices`), never its position, so removing one entry removes only its resource.
5. **Versions never change.** `s3-buckets@1` must keep its behaviour while intents use it. A change in behaviour is `s3-buckets@2`, and both stay registered.

## When a compiler goes wrong

| What happens | Error | Class |
|---|---|---|
| The program doesn't have the compiler | `COMPILER_MISSING` | `action_required` |
| `Validate` returns `InvalidVars` | `INVALID_VARS`, naming the vars | `invalid` |
| A step returns an error, or panics | `COMPILER_FAILED` | `invalid` |
| A step returns a `*core.CompileError` | its own code | its own class |
| A default step that has nothing listed to return | `COMPILER_FAILED`, saying which step to override | `invalid` |
| The result breaks a template rule (unknown role, var or resource, a cycle, a share key from an output, a missing output) | `COMPILER_OUTPUT_INVALID` | `invalid` |

`trellis-template` refuses a template whose compiler this build doesn't carry.

## Works with

`core` (`Compiled`, `Expand`), `compiler` (calls `Registry.Compile` before resolving). The reconciler never runs a compiler: it fills the output expressions the compile saved on the intent.
