-- +goose Up
create table addresses (
  id uuid primary key default gen_random_uuid(),
  user_id uuid not null references users (id) on delete cascade,
  label text not null check (label in ('home', 'work', 'other')),
  lat double precision not null check (lat between -90 and 90),
  lng double precision not null check (lng between -180 and 180),
  detail text not null,
  created_at timestamptz not null default now(),
  last_used_at timestamptz
);
create index addresses_user_id_idx on addresses (user_id);

-- +goose Down
drop table addresses;
