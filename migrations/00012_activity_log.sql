-- +goose Up
create table activity_log (
  id bigint generated always as identity primary key,
  at timestamptz not null default now(),
  txid bigint not null default txid_current(),
  kind text not null check (kind in ('event', 'change')), -- named event vs trigger row
  action text not null,         -- 'order.accepted', or 'orders.update' for change rows
  actor_user_id uuid,           -- null = no app user (manual SQL, migration, CLI without actor)
  actor_role text,              -- customer | shop_staff | shop_owner | rider | admin | platform_owner | system
  app text,                     -- customer | merchant | rider | admin | cli | migration | system | unknown | db
  merchant_id uuid,             -- for per-shop filtering
  entity_type text,             -- order | delivery | product | user | merchant | ...
  entity_id text,
  summary text,                 -- events only: human sentence stored at write time
  before jsonb,                 -- changes: changed columns only
  after jsonb,
  meta jsonb                    -- reason, failure_reason, ip, user agent, cod amount...
);
create index activity_log_at_idx on activity_log (at desc);
create index activity_log_actor_idx on activity_log (actor_user_id, at desc);
create index activity_log_entity_idx on activity_log (entity_type, entity_id, at desc);
create index activity_log_merchant_idx on activity_log (merchant_id, at desc);
create index activity_log_txid_idx on activity_log (txid);
-- Serves burst grouping of failed logins and phone search over auth.* events.
create index activity_log_auth_phone_idx on activity_log ((meta ->> 'phone'), at) where action like 'auth.%';

-- Append-only: history cannot be edited, deleted or truncated through SQL.
-- +goose StatementBegin
create function activity_log_append_only() returns trigger language plpgsql as $$
begin
  raise exception 'activity_log is append-only (% not allowed)', tg_op using errcode = 'insufficient_privilege';
end;
$$;
-- +goose StatementEnd
create trigger append_only_activity_log_row before update or delete on activity_log
  for each row execute function activity_log_append_only();
create trigger append_only_activity_log_truncate before truncate on activity_log
  for each statement execute function activity_log_append_only();

-- Change trigger shared by every audited table: one 'change' row per insert/update/delete.
--   actor, role and app come from set_config('app.actor_id' | 'app.actor_role' | 'app.app', ..., true), set once per
--   transaction by the service layer; missing => actor null, app 'db' (a direct database change).
--   Columns ignored (churn, no audit value): merchants.next_order_number, riders.last_lat/last_lng/last_seen_at,
--   deliveries.code_attempts. An update that changes only ignored columns writes nothing.
--   auth_identities.secret_hash is never logged; a changed hash is recorded as meta {"password_changed": true}.
-- +goose StatementBegin
create function activity_change() returns trigger language plpgsql as $$
declare
  ignored text[] := case tg_table_name
    when 'merchants' then array['next_order_number']
    when 'riders' then array['last_lat', 'last_lng', 'last_seen_at']
    when 'deliveries' then array['code_attempts']
    else array[]::text[] end;
  strip text[] := ignored || case when tg_table_name = 'auth_identities' then array['secret_hash'] else array[]::text[] end;
  o jsonb := case when tg_op = 'INSERT' then null else to_jsonb(old) end;
  n jsonb := case when tg_op = 'DELETE' then null else to_jsonb(new) end;
  row_j jsonb := coalesce(n, o);
  b jsonb;
  a jsonb;
  meta_j jsonb;
  actor uuid;
  mid uuid;
  eid text;
  etype text;
begin
  if tg_table_name = 'auth_identities' and tg_op = 'UPDATE' and (o ->> 'secret_hash') is distinct from (n ->> 'secret_hash') then
    meta_j := '{"password_changed": true}'::jsonb;
  end if;

  if tg_op = 'UPDATE' then
    select coalesce(jsonb_object_agg(k, o -> k), '{}'), coalesce(jsonb_object_agg(k, n -> k), '{}')
      into b, a
      from jsonb_object_keys(n) k
      where (o -> k) is distinct from (n -> k) and k <> all (strip);
    if a = '{}'::jsonb and meta_j is null then
      return null; -- only ignored columns changed
    end if;
  else
    b := case when o is null then null else o - strip end;
    a := case when n is null then null else n - strip end;
  end if;

  begin
    actor := nullif(current_setting('app.actor_id', true), '')::uuid;
  exception when others then
    actor := null; -- a malformed setting must never fail the business write
  end;

  eid := case tg_table_name
    when 'merchant_members' then (row_j ->> 'merchant_id') || ':' || (row_j ->> 'user_id')
    when 'merchant_customers' then (row_j ->> 'merchant_id') || ':' || (row_j ->> 'user_id')
    else coalesce(row_j ->> 'id', row_j ->> 'user_id') end;
  etype := case tg_table_name
    when 'users' then 'user'
    when 'auth_identities' then 'auth_identity'
    when 'merchants' then 'merchant'
    when 'merchant_members' then 'merchant_member'
    when 'merchant_customers' then 'merchant_customer'
    when 'platform_admins' then 'platform_admin'
    when 'riders' then 'rider'
    when 'products' then 'product'
    when 'orders' then 'order'
    when 'order_items' then 'order_item'
    when 'deliveries' then 'delivery'
    when 'addresses' then 'address'
    else tg_table_name end;
  mid := case tg_table_name
    when 'merchants' then (row_j ->> 'id')::uuid
    when 'order_items' then (select merchant_id from orders where id = (row_j ->> 'order_id')::uuid)
    when 'deliveries' then (select merchant_id from orders where id = (row_j ->> 'order_id')::uuid)
    else nullif(row_j ->> 'merchant_id', '')::uuid end;

  insert into activity_log (kind, action, actor_user_id, actor_role, app, merchant_id, entity_type, entity_id, before, after, meta)
  values ('change', tg_table_name || '.' || lower(tg_op), actor,
    nullif(current_setting('app.actor_role', true), ''),
    coalesce(nullif(current_setting('app.app', true), ''), 'db'),
    mid, etype, eid, b, a, meta_j);
  return null;
end;
$$;
-- +goose StatementEnd

create trigger activity_users after insert or update or delete on users for each row execute function activity_change();
create trigger activity_auth_identities after insert or update or delete on auth_identities for each row execute function activity_change();
create trigger activity_merchants after insert or update or delete on merchants for each row execute function activity_change();
create trigger activity_merchant_members after insert or update or delete on merchant_members for each row execute function activity_change();
create trigger activity_merchant_customers after insert or update or delete on merchant_customers for each row execute function activity_change();
create trigger activity_platform_admins after insert or update or delete on platform_admins for each row execute function activity_change();
create trigger activity_riders after insert or update or delete on riders for each row execute function activity_change();
create trigger activity_products after insert or update or delete on products for each row execute function activity_change();
create trigger activity_orders after insert or update or delete on orders for each row execute function activity_change();
create trigger activity_order_items after insert or update or delete on order_items for each row execute function activity_change();
create trigger activity_deliveries after insert or update or delete on deliveries for each row execute function activity_change();
create trigger activity_addresses after insert or update or delete on addresses for each row execute function activity_change();

-- Roles. tazafy_owner runs migrations and owns the tables; tazafy_app is what the API connects as and cannot
-- edit history or touch triggers. Roles are cluster-wide, so create them only if missing (nologin: ops enable login
-- and set passwords), and skip quietly where the migrating user may not create roles (dev/test: one user runs all).
-- Grants apply to the schema being migrated and only when tazafy_app exists, so a single-user setup is unaffected.
-- +goose StatementBegin
do $$
declare s text := current_schema();
begin
  -- Concurrent migrations (parallel test packages) may race to create a role: treat that as success.
  begin
    create role tazafy_owner nologin;
  exception when duplicate_object or unique_violation then null;
    when insufficient_privilege then raise notice 'cannot create role tazafy_owner; create it manually';
  end;
  begin
    create role tazafy_app nologin;
  exception when duplicate_object or unique_violation then null;
    when insufficient_privilege then raise notice 'cannot create role tazafy_app; create it manually';
  end;
  if exists (select 1 from pg_roles where rolname = 'tazafy_app') then
    execute format('grant usage on schema %I to tazafy_app', s);
    execute format('grant select, insert, update, delete on all tables in schema %I to tazafy_app', s);
    execute format('grant usage, select on all sequences in schema %I to tazafy_app', s);
    execute format('revoke update, delete, truncate on activity_log from tazafy_app');
    execute format('alter default privileges in schema %I grant select, insert, update, delete on tables to tazafy_app', s);
    execute format('alter default privileges in schema %I grant usage, select on sequences to tazafy_app', s);
  end if;
end;
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
do $$
declare s text := current_schema();
begin
  if exists (select 1 from pg_roles where rolname = 'tazafy_app') then
    execute format('alter default privileges in schema %I revoke select, insert, update, delete on tables from tazafy_app', s);
    execute format('alter default privileges in schema %I revoke usage, select on sequences from tazafy_app', s);
  end if;
end;
$$;
-- +goose StatementEnd
drop trigger activity_users on users;
drop trigger activity_auth_identities on auth_identities;
drop trigger activity_merchants on merchants;
drop trigger activity_merchant_members on merchant_members;
drop trigger activity_merchant_customers on merchant_customers;
drop trigger activity_platform_admins on platform_admins;
drop trigger activity_riders on riders;
drop trigger activity_products on products;
drop trigger activity_orders on orders;
drop trigger activity_order_items on order_items;
drop trigger activity_deliveries on deliveries;
drop trigger activity_addresses on addresses;
drop function activity_change();
drop table activity_log;
drop function activity_log_append_only();
