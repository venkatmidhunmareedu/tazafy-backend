-- +goose Up
-- What the customer wants beyond the listed items. The shop confirms it by phone and adds lines.
alter table orders add column note text check (char_length(note) <= 300);

-- A line is either a catalog product or text the shop typed for this order only.
alter table order_items
  alter column product_id drop not null,
  add column name text,
  add constraint order_items_product_or_name check ((product_id is null) = (name is not null));

-- +goose Down
delete from order_items where product_id is null;
alter table order_items drop constraint order_items_product_or_name, drop column name, alter column product_id set not null;
alter table orders drop column note;
