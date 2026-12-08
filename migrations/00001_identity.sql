-- +goose Up
create table users (
  id uuid primary key default gen_random_uuid(),
  phone text not null unique check (phone ~ '^[6-9][0-9]{9}$'),
  name text not null,
  blocked_at timestamptz,
  created_at timestamptz not null default now()
);

create table auth_identities (
  id uuid primary key default gen_random_uuid(),
  user_id uuid not null references users (id) on delete cascade,
  provider text not null check (provider in ('google', 'password')),
  subject text not null,
  secret_hash text,
  created_at timestamptz not null default now(),
  unique (provider, subject)
);
create index auth_identities_user_id_idx on auth_identities (user_id);

-- +goose Down
drop table auth_identities;
drop table users;
