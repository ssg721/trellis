-- Additive upgrade for databases created before template-defined uniqueness.
begin;
alter table trellis.intents add column if not exists idempotency_key jsonb;
create unique index if not exists intents_live_idempotency_key
    on trellis.intents (definition, idempotency_key)
    where deleted_at is null and idempotency_key is not null;
commit;
