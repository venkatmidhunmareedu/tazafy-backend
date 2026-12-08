-- +goose Up
alter table orders
  add column delivery_lat double precision check (delivery_lat between -90 and 90),
  add column delivery_lng double precision check (delivery_lng between -180 and 180),
  add constraint orders_delivery_point_both_or_neither check ((delivery_lat is null) = (delivery_lng is null));

-- +goose Down
alter table orders
  drop constraint orders_delivery_point_both_or_neither,
  drop column delivery_lat,
  drop column delivery_lng;
