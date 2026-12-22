# Trellis

**Teams ask for infrastructure through an API. Trellis creates it, or safely reuses what already exists.**

A team sends an **intent**: "payments needs these buckets". Trellis works out which resources that means, where they go and which ones already exist. Then it keeps the cloud matching what was asked.

It runs on Postgres and a few small programs.

> **Status:** works end to end against a fake cloud. The AWS and Azure providers are written, and tested against stand-ins for those clouds, not yet real accounts. **There is no login yet:** anyone who can reach the API can act for any team, so run it only where you trust everyone. [What's built](#whats-built).

## Why it exists

Terraform is good at describing infrastructure. It's harder to use as a shared service for many teams:

| Problem | What Trellis does |
|---|---|
| **No simple API for other teams.** They change files, open pull requests and wait for a pipeline. | One REST call. The answer says straight away if the request can't be met. |
| **No central view.** State is split across many files, and nobody sees it all. | Every resource, its owner and everyone who uses it are in one Postgres graph. |
| **State files** to store, lock and repair. | No state files. Postgres holds the state, and transactions keep it consistent. |
| **Complex orchestration is hard.** When some steps are slow, fail halfway or live in another state file, you write scripts and pipelines to hold it together. | A template says what depends on what. Trellis works out the order, waits until each resource is ready, retries, and carries on after a crash. |
| **Sharing is manual.** Two teams make two log buckets, or one team deletes what another depends on. | Sharing is built in. A shared resource has one owner. When the owner leaves, another user takes it over, and only the last one to leave removes it. |

## What it looks like

The payments team wants a private way from its AWS account to a service, SQS here:

```bash
curl -X POST localhost:8080/v1/intents -d '{
  "definition": "interface-endpoint", "team": "payments", "name": "sqs",
  "vars": {
    "account": "111111111111", "region": "us-east-1",
    "service_name": "com.amazonaws.us-east-1.sqs",
    "dns_name": "sqs",
    "security_groups": ["endpoints"],
    "environment": "development",
    "business_unit": "payments",
    "tenant": "example-tenant",
    "orgId": "example-org",
    "endpoint_type": "interface"
  }}'
```

Trellis answers `202`. Then it does the rest, in order:

| | |
|---|---|
| **Finds** what exists already | The subnets with `private` in their name, the security groups by name, the hosted zone |
| **Makes** what doesn't | The interface endpoint, and the DNS name `sqs.trellis.internal` that points at it |

`GET /v1/intents/{id}` shows `ready`, the endpoint's id and its DNS name once they exist. If a security group or the zone is missing, or the DNS name is taken, it makes nothing, says so and waits. Deleting the intent deletes the endpoint and the DNS name, and nothing it only found.

This is the one intent type so far: [templates/interface-endpoint.yaml](templates/interface-endpoint.yaml).

## What it does

- **Templates, not cloud details.** The people who know a resource write its template once, and choose what callers may set. Callers send a few vars. Most templates are YAML; one that needs logic adds a small Go compiler.
- **The same request, any environment.** Only where it goes differs: callers name an account and region, or say it in business terms and a mapping file turns that into one.
- **Uses what is there.** A template can look up existing resources by name. Trellis never changes or deletes those.
- **Safe to repeat.** Sending the same request twice gives one intent. A crash halfway through a cloud call doesn't make a second resource.
- **Right order, both ways.** Resources are made after the ones they need, and deleted before them.
- **Kept as asked.** What somebody changes or deletes by hand is put back within about 5 minutes.
- **Only the difference.** An update touches only what changed. When a resource's output changes, the ones that use it are updated.
- **Errors that say what to do.** Temporary problems retry on their own. Ones that need a person wait, and can be retried. Invalid requests stop.
- **Guard rails.** A team can be limited to certain accounts and regions.
- **A view for operators.** `GET /v1/resources` and `GET /v1/graph` show who owns and uses what.

**What it isn't:** a workflow engine, or a replacement for every Terraform module. It handles resources that many teams ask for again and again.

## How it works

```mermaid
flowchart TD
    U([Team]) -->|POST /v1/intents| API[api: check and store the intent]
    API --> C
    subgraph C [compiler]
        direction TB
        I[intenttype: which resources?] --> R[resolver: which environment?]
        R --> K[core: fill in the values]
        K --> P[plan: create, reuse or share?]
    end
    C -->|one transaction| DB[(Postgres)]
    DB --> REC[reconciler: what is due, in order]
    REC --> PR[provider, a separate component: one safe cloud call]
    PR --> CL([Cloud])
```

Everything above Postgres happens inside the request. Everything below runs in the background, and saves its results back to Postgres. The two halves never call each other, so either can restart and carry on.

[internal/README.md](internal/README.md) explains each package. [provider/README.md](provider/README.md) explains providers: how to add a cloud, and how to run one as a sidecar.

## Run it

**With Docker**, nothing else is needed:

```bash
make up        # everything, with a fake cloud. make down stops it
```

Then open **http://localhost:8080/**: a page to create intents, follow their status, edit, retry and delete them. Each program runs in its own container, with its own memory limit. Intents are kept between runs. For a real AWS sandbox account, see [provider/aws/README.md](provider/aws/README.md) (`make up-aws`). For Azure, see [provider/azure/README.md](provider/azure/README.md) (`make up-azure`).

**Without Docker**, for working on the code. Needs Go 1.26 and a running Postgres 16 (Homebrew, Postgres.app or Docker; its command-line tools aren't needed). By default Trellis uses the database `trellis` at `localhost:5432` as your user, and creates it if it's missing.

```bash
make run
```

`make run` builds the programs, sets up the database the first time (creates `trellis`, applies the schema, publishes `templates/`), and starts the API, compiler and reconciler with their logs side by side. Ctrl-C stops all three. Intents are kept between runs.

| Command | Does |
|---|---|
| `make up`, `make up-aws`, `make up-azure`, `make down` | Everything in Docker: with the fake cloud, with AWS, with Azure, stop |
| `make run` | Build, set up the database if needed, start everything |
| `make db` | Only set up the database (never deletes anything) |
| `make db-reset` | Start from an empty database: drops every intent and resource |
| `make run DB_URL=postgres://… ADDR=:9090` | Another database or port (`TRELLIS_DB_URL` works too) |

No Postgres yet? `docker run -d --name trellis-pg -p 5432:5432 -e POSTGRES_USER=$USER -e POSTGRES_HOST_AUTH_METHOD=trust postgres:16`, then `make run`.

## What's built

| | |
|---|---|
| **Works today** | Create, replace, delete and list intents · dependencies and outputs · errors and retries · sharing · placement and team limits · Go compilers for templates · a web page |
| **Not yet** | Login and permissions · moving an intent to a new template version · previewing a change · using or importing resources Trellis didn't make |

## Develop

| Command | Does |
|---|---|
| `make gen` | Regenerate `internal/api/api.gen.go` (oapi-codegen) and `internal/store` (sqlc). Commit the result. |
| `make lint` | `go vet`, `gofmt`, and the import rules: `internal/core` and `internal/compiler/plan` stay pure, `provider/` stays apart |
| `make test` | Unit and database tests. Database tests need `TRELLIS_TEST_DB_URL` (a Postgres that may create databases) and skip without it. |
| `make e2e` | The exit checks: real programs against a fresh database |

| Path | What |
|---|---|
| `cmd/` | The programs: API, compiler, reconciler, the providers, template tool, database setup |
| `internal/` | The engine, [explained here](internal/README.md) |
| `provider/` | The clouds, separate from the engine, [explained here](provider/README.md) |
| `compose.yaml`, `compose.aws.yaml`, `compose.azure.yaml`, `Dockerfile` | Everything in Docker |
| `templates/` | Intent templates: `interface-endpoint` |
| `examples/azure/` | An intent template for Azure: `storage-account` |
| `api/openapi.yaml`, `sql/` | The API spec, the schema and the queries |
| `test/e2e/`, `test/intents/` | The exit checks, and the intent types only they use |

## License

[Apache 2.0](LICENSE). Copyright 2026 ssg721.
