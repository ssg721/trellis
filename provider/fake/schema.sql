-- The fake provider's own storage. It shares nothing with the engine's
-- schema, and may live in another database. Running this again changes nothing.
create schema if not exists fake_cloud;

-- The "cloud". In Postgres, so it survives a restart like a real one. node_id
-- is the trellis:node_id tag: unique, so a retried create finds what exists.
create table if not exists fake_cloud.resources (
    external_id  text        primary key,
    node_id      uuid        not null unique,
    type         text        not null,
    target       jsonb       not null,
    properties   jsonb       not null,
    outputs      jsonb       not null,
    -- The idempotency token of the call that created it, and of the last
    -- call: a create repeated after a crash carries the same one.
    create_token text        not null,
    last_token   text        not null,
    ready_at     timestamptz not null default now(),   -- later: still being created
    created_at   timestamptz not null default now(),
    updated_at   timestamptz not null default now()
);

-- Failures to inject. A fault matches a resource type, or one node;
-- `remaining` calls fail, then it is spent (null: until the row is deleted).
create table if not exists fake_cloud.faults (
    id         bigint  generated always as identity primary key,
    type       text,
    node_id    uuid,
    operation  text,                 -- apply, delete, read or lookup; null: all but read
    class      text    not null,
    code       text    not null default 'FAKE_FAULT',
    message    text    not null default 'injected by the fake provider',
    remaining  integer,
    constraint faults_target check (type is not null or node_id is not null),
    constraint faults_class_known check (class in ('transient', 'action_required', 'invalid')),
    constraint faults_operation_known check (operation is null or operation in ('apply', 'delete', 'read', 'lookup')),
    constraint faults_remaining_positive check (remaining is null or remaining >= 0)
);
