-- Trellis schema: intent types and intents; the graph.
-- Run once on an empty database:  psql -v ON_ERROR_STOP=1 -f sql/schema.sql
-- Postgres 16. Replaces nothing yet; sql/create_all.sql is the older format.

begin;

create extension if not exists btree_gist;  -- '=' on scalar columns inside GiST (EXCLUDE)

create schema trellis;

-- ---------------------------------------------------------------------------
-- intent_definitions: one row per published version of an intent type.
-- A published version never changes. Only its status moves, and only
-- forward: active -> deprecated -> retired.
-- ---------------------------------------------------------------------------

create table trellis.intent_definitions (
    name          text        not null,
    version       integer     not null,
    status        text        not null default 'active',
    contract      jsonb       not null,  -- {"vars": <JSON Schema>, "outputs": <JSON Schema>}
    template      jsonb       not null,  -- the compiled template: roles, resources, outputs...
    content_hash  text        not null,  -- SHA-256 of the template source, hex
    created_at    timestamptz not null default now(),

    primary key (name, version),

    constraint intent_definitions_name_format
        check (name ~ '^[a-z]([a-z0-9-]*[a-z0-9])?$' and length(name) <= 63),
    constraint intent_definitions_version_positive
        check (version >= 1),
    constraint intent_definitions_status_known
        check (status in ('active', 'deprecated', 'retired')),
    -- coalesce: a CHECK that evaluates to NULL passes, and a missing key gives NULL.
    constraint intent_definitions_contract_shape
        check (coalesce(jsonb_typeof(contract -> 'vars'), '') = 'object'
           and coalesce(jsonb_typeof(contract -> 'outputs'), '') = 'object'),
    constraint intent_definitions_template_object
        check (jsonb_typeof(template) = 'object'),
    constraint intent_definitions_content_hash_format
        check (content_hash ~ '^[0-9a-f]{64}$')
);

create function trellis.intent_definitions_guard() returns trigger
language plpgsql as $$
declare
    rank constant jsonb := '{"active": 1, "deprecated": 2, "retired": 3}';
begin
    if (new.name, new.version, new.contract, new.template, new.content_hash, new.created_at)
       is distinct from
       (old.name, old.version, old.contract, old.template, old.content_hash, old.created_at)
    then
        raise exception 'intent definition %@% is published and cannot change; publish a new version',
            old.name, old.version
            using errcode = 'check_violation';
    end if;

    if (rank ->> new.status)::int < (rank ->> old.status)::int then
        raise exception 'intent definition %@%: status can only move forward (% -> % refused)',
            old.name, old.version, old.status, new.status
            using errcode = 'check_violation';
    end if;

    return new;
end;
$$;

create trigger intent_definitions_guard
    before update on trellis.intent_definitions
    for each row execute function trellis.intent_definitions_guard();

-- ---------------------------------------------------------------------------
-- intents: one row per request.
-- `request` is the envelope as stored: {definition, version, team, name, vars},
-- with defaults filled and numbers normalised by the API.
-- The other request columns are read out of it, so there is one source of
-- truth, and the hash is a plain generated column.
-- ---------------------------------------------------------------------------

create table trellis.intents (
    id                   uuid        primary key default gen_random_uuid(),
    request              jsonb       not null,

    definition           text        not null generated always as (request ->> 'definition') stored,
    version              integer     not null generated always as ((request ->> 'version')::integer) stored,
    team                 text        not null generated always as (request ->> 'team') stored,
    name                 text        not null generated always as (request ->> 'name') stored,
    vars                 jsonb       not null generated always as (request -> 'vars') stored,
    -- jsonb stores keys sorted and drops whitespace, so key order and spacing
    -- don't change the hash. `30` and `30.0` do: the API normalises them first.
    request_hash         bytea       not null generated always as (sha256(request::text::bytea)) stored,

    status               text        not null default 'pending',
    generation           bigint      not null default 1,
    compiled_generation  bigint      not null default 0,
    realized_generation  bigint      not null default 0,
    outputs              jsonb,
    -- The output expressions of the compiled generation: the template's
    -- outputs, or what its compiler made. The reconciler fills
    -- them from the nodes' outputs. Written by the compiler.
    compiled_outputs     jsonb,
    -- The concrete target per role, frozen at the first compile:
    -- {"<role>": {"provider": "...", "target": {...}}}. Written by the compiler.
    resolved             jsonb,
    -- The classified errors of the intent's nodes, without resource names:
    -- [{"class", "code", "message"}]. Written by the reconciler's roll-up.
    errors               jsonb       not null default '[]',
    -- Queryable values from vars the intent type marks as dimensions.
    -- Written by the API with the request (GET /v1/intents?dimensions[k]=v).
    dimensions           jsonb       not null default '{}',
    -- Template-selected uniqueness inputs; NULL for templates without a key.
    idempotency_key      jsonb,
    -- Set by DELETE: the compiler closes every node, the reconciler deletes
    -- them, then deleted_at is set.
    delete_requested_at  timestamptz,
    -- A compile of this generation failed with a classified error:
    -- the compiler doesn't try this generation again until compile_held_until
    -- (year 9999 for invalid: only a new spec helps; POST /retries for the rest).
    compile_held_generation  bigint,
    compile_held_until       timestamptz,
    created_at           timestamptz not null default now(),
    updated_at           timestamptz not null default now(),
    deleted_at           timestamptz,             -- set when deleted; the row is kept

    -- An intent always points to a version that exists.
    foreign key (definition, version) references trellis.intent_definitions (name, version),

    -- The envelope has exactly these five keys; nothing else is stored.
    constraint intents_request_keys
        check (jsonb_typeof(request) = 'object'
           and request ?& array['definition', 'version', 'team', 'name', 'vars']
           and request - array['definition', 'version', 'team', 'name', 'vars'] = '{}'::jsonb),
    constraint intents_request_types
        check (jsonb_typeof(request -> 'definition') = 'string'
           and jsonb_typeof(request -> 'version') = 'number'
           and jsonb_typeof(request -> 'team') = 'string'
           and jsonb_typeof(request -> 'name') = 'string'
           and jsonb_typeof(request -> 'vars') = 'object'),
    constraint intents_team_format
        check (team ~ '^[a-z]([a-z0-9-]*[a-z0-9])?$' and length(team) <= 63),
    constraint intents_name_format
        check (name ~ '^[a-z]([a-z0-9-]*[a-z0-9])?$' and length(name) <= 63),
    constraint intents_status_known
        check (status in ('pending', 'ready', 'blocked', 'failed', 'deleting')),
    -- The compiler can't be ahead of the API, nor the reconciler ahead of the compiler.
    constraint intents_generations_ordered
        check (generation >= 1
           and compiled_generation between 0 and generation
           and realized_generation between 0 and compiled_generation),
    constraint intents_outputs_object
        check (outputs is null or jsonb_typeof(outputs) = 'object'),
    constraint intents_resolved_object
        check (resolved is null or jsonb_typeof(resolved) = 'object'),
    constraint intents_errors_array
        check (coalesce(jsonb_typeof(errors), '') = 'array'),
    constraint intents_dimensions_object
        check (coalesce(jsonb_typeof(dimensions), '') = 'object')
);

-- The same request twice is one intent, among live intents.
create unique index intents_live_request_hash
    on trellis.intents (request_hash)
    where deleted_at is null;

-- A team can't have two live intents with the same name (the API's 409).
create unique index intents_live_team_name
    on trellis.intents (team, name)
    where deleted_at is null;

-- The key spans teams, names, regions and template versions as declared by the template.
create unique index intents_live_idempotency_key
    on trellis.intents (definition, idempotency_key)
    where deleted_at is null and idempotency_key is not null;

-- GET /v1/intents?dimensions[k]=v, among live intents.
create index intents_live_dimensions
    on trellis.intents using gin (dimensions jsonb_path_ops)
    where deleted_at is null;

-- GET /v1/intents?sort=recent, among live intents.
create index intents_live_recent
    on trellis.intents (updated_at desc, id desc)
    where deleted_at is null;

-- Compiler pickup: intents whose latest spec isn't in the graph yet.
create index intents_to_compile
    on trellis.intents (updated_at)
    where generation > compiled_generation and deleted_at is null;

-- Reconciler roll-up: intents not fully realised, or being applied again.
create index intents_to_realize
    on trellis.intents (updated_at)
    where (compiled_generation > realized_generation or status <> 'ready') and deleted_at is null;

-- ===========================================================================
-- The graph. Infrastructure is versioned; bookkeeping is not.
-- ===========================================================================

-- One row per graph type. A compile locks its row and bumps current_version,
-- so version N is committed before anyone gets N+1.
create table trellis.graph (
    id               bigint      generated always as identity primary key,
    graph_type       text        not null unique,
    current_version  integer     not null default 0 check (current_version >= 0),
    created_at       timestamptz not null default now(),
    updated_at       timestamptz not null default now()
);

-- One row per version of a resource, valid for a range of graph versions.
-- A row is live while upper_inf(version).
create table trellis.node (
    id          bigint      generated always as identity primary key,
    graph_id    bigint      not null references trellis.graph (id),
    node_id     uuid        not null,                  -- stable across versions
    provider    text        not null,                  -- e.g. fake, aws
    type        text        not null,                  -- e.g. Fake::Bucket
    kind        text        not null default 'managed',
    target      jsonb       not null,                  -- the concrete target
    identity    jsonb       not null,                  -- {"key": ..., "target": ...}
    properties  jsonb       not null,                  -- the rendered desired config
    tags        jsonb       not null default '{}',
    dimensions  jsonb       not null default '{}',
    -- Who wrote this version, and for which spec (history can't be backfilled).
    intent_id   uuid        not null references trellis.intents (id),
    generation  bigint      not null,
    version     int4range   not null,

    constraint node_kind_known      check (kind in ('managed', 'lookup')),
    constraint node_version_valid   check (not isempty(version) and lower(version) >= 1),
    constraint node_target_object   check (coalesce(jsonb_typeof(target), '') = 'object'),
    constraint node_identity_object check (coalesce(jsonb_typeof(identity), '') = 'object'),
    constraint node_properties_object check (coalesce(jsonb_typeof(properties), '') = 'object'),
    -- A resource never has two rows true at the same graph version.
    constraint node_one_truth_per_version
        exclude using gist (graph_id with =, node_id with =, version with &&)
);

-- Resource identity: unique per type, share key and target among live rows.
create unique index node_identity_live
    on trellis.node (graph_id, type, identity)
    where upper_inf(version);
create index node_id_live on trellis.node (graph_id, node_id) where upper_inf(version);
create index node_by_intent on trellis.node (intent_id);

-- Dependencies between nodes, by stable node_id.
create table trellis.edge (
    id            bigint    generated always as identity primary key,
    graph_id      bigint    not null references trellis.graph (id),
    edge_id       uuid      not null,
    from_node_id  uuid      not null,     -- depends on ...
    to_node_id    uuid      not null,     -- ... this node
    intent_id     uuid      not null references trellis.intents (id),
    generation    bigint    not null,
    version       int4range not null,

    constraint edge_version_valid check (not isempty(version) and lower(version) >= 1),
    constraint edge_one_truth_per_version
        exclude using gist (graph_id with =, edge_id with =, version with &&)
);
create index edge_from_live on trellis.edge (graph_id, from_node_id) where upper_inf(version);
create index edge_to_live   on trellis.edge (graph_id, to_node_id)   where upper_inf(version);

-- Which node backs each resource of an intent. Not versioned.
create table trellis.node_membership (
    intent_id      uuid        not null references trellis.intents (id),
    resource_name  text        not null,
    graph_id       bigint      not null references trellis.graph (id),
    node_id        uuid        not null,
    role           text        not null,
    created_at     timestamptz not null default now(),
    primary key (intent_id, resource_name),
    constraint node_membership_role_known check (role in ('owner', 'consumer'))
);
create unique index node_membership_one_owner
    on trellis.node_membership (graph_id, node_id) where role = 'owner';
create index node_membership_by_node on trellis.node_membership (graph_id, node_id);

-- What exists in the cloud, per node. The compiler marks a node pending at a
-- desired version; the reconciler records the result.
create table trellis.node_status (
    graph_id          bigint      not null references trellis.graph (id),
    node_id           uuid        not null,
    desired_version   integer     not null,     -- the graph version to apply
    observed_version  integer,                  -- the graph version last applied
    phase             text        not null default 'pending',
    external_id       text,
    outputs           jsonb       not null default '{}',
    error_class       text,
    last_error        jsonb,
    -- Failed calls in a row, and when the next call may run: an apply
    -- (pending, blocked), a delete (deleting) or a refresh read (ready).
    attempts          integer     not null default 0,
    next_attempt_at   timestamptz not null default now(),
    -- The dependency outputs the last successful call used, keyed
    -- "<node_id>.<output>". When one changes, the node is applied again
    -- with no spec change.
    inputs            jsonb       not null default '{}',
    -- A create the provider was asked for and hasn't answered for certain:
    -- the graph version it applies. It is finished before anything else is
    -- asked of the node, so no resource is ever lost track of.
    started_version   integer,
    -- The call that is open: its token, and the dependency outputs it was sent
    -- with, {"token", "inputs"}. Asking about it again sends the same, even if
    -- an output has changed since; that change is then applied on its own.
    open_call         jsonb,
    -- Certain answers so far. Part of the idempotency token: a call repeated
    -- because its answer was lost keeps its token, any other gets a new one.
    call_number       integer     not null default 0,
    observed_at       timestamptz,              -- last successful apply or read
    updated_at        timestamptz not null default now(),
    primary key (graph_id, node_id),
    -- deleting: closed in the graph, still to be deleted from the cloud.
    constraint node_status_phase_known check (phase in ('pending', 'ready', 'blocked', 'failed', 'deleting')),
    constraint node_status_error_class_known
        check (error_class is null or error_class in ('transient', 'action_required', 'invalid')),
    constraint node_status_outputs_object check (coalesce(jsonb_typeof(outputs), '') = 'object'),
    constraint node_status_inputs_object check (coalesce(jsonb_typeof(inputs), '') = 'object')
);
create index node_status_due
    on trellis.node_status (next_attempt_at)
    where phase in ('pending', 'blocked', 'deleting');
-- Ready nodes, oldest observation first: the reconciler reads them again to
-- notice changes made outside Trellis.
create index node_status_refresh
    on trellis.node_status (observed_at)
    where phase = 'ready';

-- ---------------------------------------------------------------------------
-- apply_change: the one graph commit.
-- Takes the compiler's GraphChange and, in one call under the graph row lock:
-- bumps the graph version, closes and opens node and edge versions, replaces
-- the intent's membership, marks opened nodes pending and closed-only nodes
-- deleting (the reconciler deletes them from the cloud), and sets
-- compiled_generation, but only while it is below the change's generation
-- (a stale compile can't overwrite a newer one). No business rules here.
--
-- change: {"graph_id", "intent_id", "generation", "resolved", "outputs",
--          "close": [node_id], "open": [node], "close_edges": [edge_id],
--          "open_edges": [edge], "membership": [{resource_name, node_id, role}]}
-- Returns the new graph version. Raises SQLSTATE TR001 for a stale compile,
-- TR002 when closing a node another intent uses, TR003 when joining a node
-- that is no longer live.
-- ---------------------------------------------------------------------------
create function trellis.apply_change(change jsonb) returns integer
language plpgsql as $$
declare
    g    bigint := (change ->> 'graph_id')::bigint;
    i    uuid   := (change ->> 'intent_id')::uuid;
    gen  bigint := (change ->> 'generation')::bigint;
    v    integer;
begin
    update trellis.graph
       set current_version = current_version + 1, updated_at = now()
     where id = g
    returning current_version into v;
    if v is null then
        raise exception 'apply_change: no graph %', g;
    end if;

    update trellis.intents
       set compiled_generation = gen,
           resolved = coalesce(change -> 'resolved', resolved),
           compiled_outputs = coalesce(change -> 'outputs', compiled_outputs),
           compile_held_generation = null, compile_held_until = null,
           updated_at = now()
     where id = i and compiled_generation < gen and generation >= gen and deleted_at is null;
    if not found then
        raise exception 'apply_change: stale compile of intent % at generation %', i, gen
            using errcode = 'TR001';
    end if;

    -- Sharing guards, checked under the graph lock, so they hold
    -- even when two compiles planned from the same snapshot:
    -- a node another intent still uses can't be closed (TR002) ...
    if exists (select 1 from trellis.node_membership m
                where m.graph_id = g and m.intent_id <> i
                  and m.node_id in (select (x #>> '{}')::uuid from jsonb_array_elements(change -> 'close') x)) then
        raise exception 'apply_change: a closed node is still used by another intent'
            using errcode = 'TR002';
    end if;
    -- ... and a consumer can only join a node that is still live (TR003).
    if exists (select 1 from jsonb_to_recordset(change -> 'membership') as x(node_id uuid, role text)
                where x.role = 'consumer'
                  and not exists (select 1 from trellis.node n
                                   where n.graph_id = g and n.node_id = x.node_id and upper_inf(n.version))) then
        raise exception 'apply_change: a shared node to join is no longer live'
            using errcode = 'TR003';
    end if;

    update trellis.node
       set version = int4range(lower(version), v)
     where graph_id = g and upper_inf(version)
       and node_id in (select (x #>> '{}')::uuid from jsonb_array_elements(change -> 'close') x);

    insert into trellis.node (graph_id, node_id, provider, type, kind, target, identity,
                              properties, tags, dimensions, intent_id, generation, version)
    select g, n.node_id, n.provider, n.type, coalesce(n.kind, 'managed'), n.target, n.identity,
           n.properties, coalesce(n.tags, '{}'), coalesce(n.dimensions, '{}'), i, gen, int4range(v, null)
      from jsonb_to_recordset(coalesce(change -> 'open', '[]')) as n(
           node_id uuid, provider text, type text, kind text, target jsonb, identity jsonb,
           properties jsonb, tags jsonb, dimensions jsonb);

    update trellis.edge
       set version = int4range(lower(version), v)
     where graph_id = g and upper_inf(version)
       and edge_id in (select (x #>> '{}')::uuid from jsonb_array_elements(coalesce(change -> 'close_edges', '[]')) x);

    insert into trellis.edge (graph_id, edge_id, from_node_id, to_node_id, intent_id, generation, version)
    select g, e.edge_id, e.from_node_id, e.to_node_id, i, gen, int4range(v, null)
      from jsonb_to_recordset(coalesce(change -> 'open_edges', '[]')) as e(
           edge_id uuid, from_node_id uuid, to_node_id uuid);

    delete from trellis.node_membership m
     where m.intent_id = i
       and not exists (select 1 from jsonb_array_elements(change -> 'membership') x
                        where x ->> 'resource_name' = m.resource_name
                          and (x ->> 'node_id')::uuid = m.node_id);
    insert into trellis.node_membership (intent_id, resource_name, graph_id, node_id, role)
    select i, x.resource_name, g, x.node_id, x.role
      from jsonb_to_recordset(change -> 'membership') as x(resource_name text, node_id uuid, role text)
    on conflict (intent_id, resource_name) do nothing;

    insert into trellis.node_status (graph_id, node_id, desired_version)
    select g, (n ->> 'node_id')::uuid, v
      from jsonb_array_elements(coalesce(change -> 'open', '[]')) n
    on conflict (graph_id, node_id) do update
       set desired_version = excluded.desired_version, phase = 'pending', attempts = 0,
           next_attempt_at = now(), error_class = null, last_error = null, updated_at = now();

    -- Closed and not reopened: the resource is no longer wanted.
    -- desired_version is the graph version that closed it.
    update trellis.node_status s
       set phase = 'deleting', desired_version = v, attempts = 0, next_attempt_at = now(),
           error_class = null, last_error = null, updated_at = now()
     where s.graph_id = g
       and s.node_id in (select (x #>> '{}')::uuid from jsonb_array_elements(change -> 'close') x)
       and s.node_id not in (select (n ->> 'node_id')::uuid from jsonb_array_elements(coalesce(change -> 'open', '[]')) n);

    return v;
end;
$$;

-- team_targets: where a team's intents may be placed. Each row is a
-- partial target, such as {"account": "111111111111"}; a resolved target is
-- allowed when it contains one of the team's rows. A team without rows is
-- not restricted. Operators manage the rows; there is no API yet.
create table trellis.team_targets (
    team    text  not null,
    target  jsonb not null,
    primary key (team, target),
    constraint team_targets_object check (coalesce(jsonb_typeof(target), '') = 'object')
);

commit;
