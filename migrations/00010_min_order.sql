-- +goose Up
alter table merchants
  add column min_order_amount numeric(10, 2) not null default 0 check (min_order_amount >= 0);

-- +goose Down
alter table merchants drop column min_order_amount;
