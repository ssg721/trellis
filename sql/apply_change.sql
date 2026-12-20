-- apply_change: the one graph commit, and what it is made of. trellis-db setup
-- runs this file every time, so an existing database gets the latest version.
begin;

-- Before handovers, apply_change took only the change. Two versions side by
-- side would make a call with one argument ambiguous.
drop function if exists trellis.apply_change(jsonb);

-- ---------------------------------------------------------------------------
-- hand_over: gives shared nodes to new owners, as of graph version v.
--
-- Only the bookkeeping changes: who owns the node, and whose dimensions it is
-- found by. Its settings stay, and so does node_status, so the cloud isn't
-- called and a create that is under way carries on.
--
-- The new owner gets a node version of its own. The reconciler tells by it
-- whose intent waits when the node is deleted, and who sees the error.
--
-- The old owner's membership must be gone: a node has one owner at a time.
-- ---------------------------------------------------------------------------
create or replace function trellis.hand_over(g bigint, v integer, handover jsonb) returns void
language sql as $$
    update trellis.node n
       set version = int4range(lower(n.version), v)
      from jsonb_to_recordset(handover) as h(node_id uuid)
     where n.graph_id = g and n.node_id = h.node_id and upper_inf(n.version);

    insert into trellis.node (graph_id, node_id, provider, type, kind, target, identity,
                              properties, tags, dimensions, intent_id, generation, version)
    select g, n.node_id, n.provider, n.type, n.kind, n.target, n.identity,
           n.properties, n.tags, coalesce(h.dimensions, '{}'), h.intent_id, h.generation, int4range(v, null)
      from jsonb_to_recordset(handover) as h(node_id uuid, intent_id uuid, generation bigint, dimensions jsonb)
      join trellis.node n on n.graph_id = g and n.node_id = h.node_id and upper(n.version) = v;

    update trellis.node_membership m
       set role = 'owner'
      from jsonb_to_recordset(handover) as h(node_id uuid, intent_id uuid)
     where m.graph_id = g and m.node_id = h.node_id and m.intent_id = h.intent_id;
$$;

-- ---------------------------------------------------------------------------
-- apply_change: the one graph commit.
-- Takes the compiler's GraphChange and, in one call under the graph row lock:
-- bumps the graph version, closes and opens node and edge versions, replaces
-- the intent's membership, hands the shared nodes it leaves to new owners,
-- marks opened nodes pending and closed-only nodes deleting (the reconciler
-- deletes them from the cloud), and sets compiled_generation, but only while
-- it is below the change's generation (a stale compile can't overwrite a newer
-- one). No business rules here.
--
-- change: {"graph_id", "intent_id", "generation", "resolved", "outputs",
--          "close": [node_id], "open": [node], "close_edges": [edge_id],
--          "open_edges": [edge], "membership": [{resource_name, node_id, role}]}
-- handover: [{node_id, intent_id, generation, dimensions}], where intent_id is
--          the new owner and generation the one the plan saw it at.
--
-- Returns the new graph version. Raises an SQLSTATE when the graph is no longer
-- what the plan was made from, and the compiler must plan again:
--   TR001  a newer spec of this intent is compiled already
--   TR002  it removes a node another intent uses
--   TR003  who uses or owns a shared node has changed
-- ---------------------------------------------------------------------------
create or replace function trellis.apply_change(change jsonb, handover jsonb default '[]') returns integer
language plpgsql as $$
declare
    g        bigint := (change ->> 'graph_id')::bigint;
    i        uuid   := (change ->> 'intent_id')::uuid;
    gen      bigint := (change ->> 'generation')::bigint;
    -- A node to update is closed and opened again. One that is only closed is
    -- no longer wanted.
    closing  uuid[] := array(select x::uuid from jsonb_array_elements_text(change -> 'close') x);
    unwanted uuid[] := array(select unnest(closing) except
                             select (n ->> 'node_id')::uuid from jsonb_array_elements(change -> 'open') n);
    v        integer;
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
    -- a node another intent still uses can be updated, but not removed ...
    if exists (select 1 from trellis.node_membership m
                where m.graph_id = g and m.intent_id <> i and m.node_id = any (unwanted)) then
        raise exception 'apply_change: a closed node is still used by another intent'
            using errcode = 'TR002';
    end if;
    -- ... a consumer can only join a node that is still live ...
    if exists (select 1 from jsonb_to_recordset(change -> 'membership') as x(node_id uuid, role text)
                where x.role = 'consumer'
                  and not exists (select 1 from trellis.node n
                                   where n.graph_id = g and n.node_id = x.node_id and upper_inf(n.version))) then
        raise exception 'apply_change: a shared node to join is no longer live'
            using errcode = 'TR003';
    end if;
    -- ... a new owner must still be the consumer the plan saw. Its intent is
    -- only read, not locked: a change to it may be waiting for this very graph
    -- lock, and is caught by the next guard when it gets it ...
    if exists (select 1 from jsonb_to_recordset(handover) as h(node_id uuid, intent_id uuid, generation bigint)
                where not exists (select 1 from trellis.node_membership m
                                    join trellis.intents heir on heir.id = m.intent_id
                                   where m.graph_id = g and m.node_id = h.node_id and m.intent_id = h.intent_id
                                     and m.role = 'consumer' and heir.delete_requested_at is null
                                     and heir.generation = h.generation and heir.compiled_generation = h.generation)) then
        raise exception 'apply_change: the new owner of a shared node has changed'
            using errcode = 'TR003';
    end if;
    -- ... and an owner keeps its node, closes it or hands it over. One that
    -- does none of these planned as a consumer, and was made the owner since.
    if exists (select 1 from trellis.node_membership m
                where m.graph_id = g and m.intent_id = i and m.role = 'owner' and m.node_id <> all (closing)
                  and not exists (select 1 from jsonb_to_recordset(handover) as h(node_id uuid)
                                   where h.node_id = m.node_id)
                  and not exists (select 1 from jsonb_to_recordset(change -> 'membership') as x(node_id uuid, role text)
                                   where x.node_id = m.node_id and x.role = 'owner')) then
        raise exception 'apply_change: intent % owns a shared node its plan doesn''t know it owns', i
            using errcode = 'TR003';
    end if;

    update trellis.node
       set version = int4range(lower(version), v)
     where graph_id = g and upper_inf(version) and node_id = any (closing);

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
       and edge_id in (select x::uuid from jsonb_array_elements_text(coalesce(change -> 'close_edges', '[]')) x);

    -- The edges of a node handed over are its new owner's.
    insert into trellis.edge (graph_id, edge_id, from_node_id, to_node_id, intent_id, generation, version)
    select g, e.edge_id, e.from_node_id, e.to_node_id, coalesce(h.intent_id, i), coalesce(h.generation, gen), int4range(v, null)
      from jsonb_to_recordset(coalesce(change -> 'open_edges', '[]')) as e(
           edge_id uuid, from_node_id uuid, to_node_id uuid)
      left join jsonb_to_recordset(handover) as h(node_id uuid, intent_id uuid, generation bigint)
        on h.node_id = e.from_node_id;

    delete from trellis.node_membership m
     where m.intent_id = i
       and not exists (select 1 from jsonb_array_elements(change -> 'membership') x
                        where x ->> 'resource_name' = m.resource_name
                          and (x ->> 'node_id')::uuid = m.node_id);
    insert into trellis.node_membership (intent_id, resource_name, graph_id, node_id, role)
    select i, x.resource_name, g, x.node_id, x.role
      from jsonb_to_recordset(change -> 'membership') as x(resource_name text, node_id uuid, role text)
    on conflict (intent_id, resource_name) do nothing;

    perform trellis.hand_over(g, v, handover);

    insert into trellis.node_status (graph_id, node_id, desired_version)
    select g, (n ->> 'node_id')::uuid, v
      from jsonb_array_elements(coalesce(change -> 'open', '[]')) n
    on conflict (graph_id, node_id) do update
       set desired_version = excluded.desired_version, phase = 'pending', attempts = 0,
           next_attempt_at = now(), error_class = null, last_error = null, updated_at = now();

    -- desired_version is the graph version that closed it.
    update trellis.node_status s
       set phase = 'deleting', desired_version = v, attempts = 0, next_attempt_at = now(),
           error_class = null, last_error = null, updated_at = now()
     where s.graph_id = g and s.node_id = any (unwanted);

    return v;
end;
$$;

commit;
