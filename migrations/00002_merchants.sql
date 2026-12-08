-- +goose Up
create table merchants (
  id uuid primary key default gen_random_uuid(),
  name text not null,
  is_open boolean not null default true,
  cod_cap_unknown numeric(10, 2) not null default 500 check (cod_cap_unknown >= 0),
  next_order_number integer not null default 1,
  created_at timestamptz not null default now()
);

create table merchant_members (
  user_id uuid not null references users (id),
  merchant_id uuid not null references merchants (id),
  role text not null check (role in ('owner', 'staff')),
  created_at timestamptz not null default now(),
  primary key (user_id, merchant_id)
);
create index merchant_members_merchant_id_idx on merchant_members (merchant_id);

create table merchant_customers (
  merchant_id uuid not null references merchants (id),
  user_id uuid not null references users (id),
  trust_level text not null default 'unknown' check (trust_level in ('unknown', 'trusted', 'blocked')),
  strikes integer not null default 0 check (strikes >= 0),
  trusted_at timestamptz,
  created_at timestamptz not null default now(),
  primary key (merchant_id, user_id)
);

-- +goose Down
drop table merchant_customers;
drop table merchant_members;
drop table merchants;
