-- +goose Up
create table orders (
  id uuid primary key default gen_random_uuid(),
  merchant_id uuid not null references merchants (id),
  order_number integer not null,
  customer_id uuid not null references users (id),
  idempotency_key uuid not null unique,
  -- Snapshot of customer details at order time.
  customer_name text not null,
  customer_phone text not null,
  address text not null,
  status text not null default 'placed' check (status in ('placed', 'accepted', 'packing', 'ready', 'cancelled')),
  delivery_code text check (delivery_code ~ '^[0-9]{4}$'),
  total_amount numeric(10, 2) not null check (total_amount >= 0),
  cancel_reason text,
  -- Fulfillment-cost tracking (filled in later).
  delivery_distance_km numeric(6, 2),
  delivery_time_minutes integer,
  delivery_cost numeric(10, 2),
  created_at timestamptz not null default now(),
  unique (merchant_id, order_number)
);
create index orders_merchant_status_idx on orders (merchant_id, status);
create index orders_customer_created_idx on orders (customer_id, created_at desc);

create table order_items (
  id uuid primary key default gen_random_uuid(),
  order_id uuid not null references orders (id) on delete cascade,
  product_id uuid not null references products (id),
  quantity integer not null check (quantity > 0),
  unit_price numeric(10, 2) not null check (unit_price >= 0)
);
create index order_items_order_id_idx on order_items (order_id);

-- Observability: logs checkout failures for debugging customer complaints.
create table app_errors (
  id uuid primary key default gen_random_uuid(),
  idempotency_key uuid,
  error_type text not null,
  phone text,
  context text,
  created_at timestamptz not null default now()
);

-- +goose Down
drop table app_errors;
drop table order_items;
drop table orders;
