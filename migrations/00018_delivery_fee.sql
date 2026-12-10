-- +goose Up
-- The fee is off until the shop has a location and a rate (or base fee) above 0.
alter table merchants
  add column lat double precision check (lat between -90 and 90),
  add column lng double precision check (lng between -180 and 180),
  add column delivery_per_km numeric(10, 2) not null default 0 check (delivery_per_km >= 0),
  add column delivery_base_fee numeric(10, 2) not null default 0 check (delivery_base_fee >= 0),
  add column delivery_free_km numeric(5, 1) not null default 0 check (delivery_free_km >= 0),
  add column delivery_max_km numeric(5, 1) check (delivery_max_km > 0),
  add column road_factor numeric(4, 2) not null default 1.3 check (road_factor >= 1);

-- total_amount includes delivery_fee.
-- delivery_distance_km already exists (00004).
alter table orders add column delivery_fee numeric(10, 2) not null default 0 check (delivery_fee >= 0);

-- +goose Down
alter table orders drop column delivery_fee;
alter table merchants drop column lat, drop column lng, drop column delivery_per_km, drop column delivery_base_fee,
  drop column delivery_free_km, drop column delivery_max_km, drop column road_factor;
