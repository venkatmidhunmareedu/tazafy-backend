-- +goose Up
create table riders (
  id uuid primary key default gen_random_uuid(),
  user_id uuid not null unique references users (id),
  is_online boolean not null default false,
  last_lat double precision,
  last_lng double precision,
  last_seen_at timestamptz,
  created_at timestamptz not null default now()
);

create table deliveries (
  id uuid primary key default gen_random_uuid(),
  order_id uuid not null unique references orders (id) on delete cascade,
  rider_id uuid references riders (id),
  status text not null default 'assigned' check (status in ('assigned', 'accepted', 'declined', 'picked_up', 'arrived', 'delivered', 'failed')),
  failure_reason text,
  cod_amount numeric(10, 2) check (cod_amount >= 0),
  assigned_at timestamptz not null default now(),
  picked_up_at timestamptz,
  code_verified_at timestamptz,
  delivered_at timestamptz,
  cod_collected_at timestamptz
);
create index deliveries_rider_status_idx on deliveries (rider_id, status);

create table rider_locations (
  id bigint generated always as identity primary key,
  rider_id uuid not null references riders (id) on delete cascade,
  lat double precision not null,
  lng double precision not null,
  at timestamptz not null default now()
);
create index rider_locations_rider_at_idx on rider_locations (rider_id, at desc);

-- +goose Down
drop table rider_locations;
drop table deliveries;
drop table riders;
