-- +goose Up
create table products (
  id uuid primary key default gen_random_uuid(),
  merchant_id uuid not null references merchants (id),
  category text not null,
  name text not null,
  description text,
  price numeric(10, 2) not null check (price >= 0),
  unit text not null,
  stock_qty integer not null default 0 check (stock_qty >= 0),
  image_url text,
  is_active boolean not null default true,
  created_at timestamptz not null default now()
);
create index products_category_idx on products (merchant_id, category) where is_active;

-- +goose Down
drop table products;
