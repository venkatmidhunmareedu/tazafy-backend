-- +goose Up
-- The shop categories, shared by every app and managed in the admin app. products.category holds the key.
create table categories (
  id uuid primary key default gen_random_uuid(),
  key text not null unique,
  name text not null,
  icon text not null default 'basket-outline', -- a MaterialCommunityIcons name
  image_url text,
  sort_order integer not null default 0,
  is_active boolean not null default true,
  created_at timestamptz not null default now()
);
create unique index categories_name_idx on categories (lower(name));

insert into categories (key, name, icon, sort_order)
select key, name, icon, ord * 10 from (values
  ('vegetables', 'Vegetables', 'carrot', 1),
  ('fruits', 'Fruits', 'fruit-watermelon', 2),
  ('dairy', 'Milk & Dairy', 'water', 3),
  ('bakery', 'Bread & Eggs', 'bread-slice', 4),
  ('staples', 'Atta & Dals', 'grain', 5),
  ('rice', 'Rice & Grains', 'rice', 6),
  ('oils', 'Oil & Ghee', 'oil', 7),
  ('spices', 'Spices', 'shaker-outline', 8),
  ('salt-sugar', 'Salt, Sugar & Jaggery', 'cube-outline', 9),
  ('dry-fruits', 'Dry Fruits & Nuts', 'peanut', 10),
  ('snacks', 'Snacks & Tea', 'cookie', 11),
  ('biscuits', 'Biscuits', 'cookie-outline', 12),
  ('drinks', 'Cold Drinks & Juices', 'bottle-soda', 13),
  ('tea-coffee', 'Tea & Coffee', 'coffee', 14),
  ('instant', 'Instant Food', 'noodles', 15),
  ('sauces', 'Sauces, Pickles & Jams', 'pot', 16),
  ('sweets', 'Chocolates & Sweets', 'candy', 17),
  ('frozen', 'Ice Cream & Frozen', 'ice-cream', 18),
  ('meat', 'Meat & Fish', 'fish', 19),
  ('baby', 'Baby Care', 'baby-bottle-outline', 20),
  ('personal-care', 'Daily Care', 'shower', 21),
  ('health', 'Health & Wellness', 'medical-bag', 22),
  ('cleaning', 'Cleaning Supplies', 'spray-bottle', 23),
  ('kitchen', 'Kitchen & Home', 'pot-steam', 24),
  ('household', 'Pooja Needs', 'candle', 25),
  ('stationery', 'Stationery', 'pencil', 26),
  ('pet', 'Pet Care', 'paw', 27)
) as v(key, name, icon, ord);

-- Anything a shop already typed that isn't in the list keeps working.
insert into categories (key, name, sort_order)
select distinct category, initcap(replace(category, '-', ' ')), 1000
from products where category not in (select key from categories)
on conflict do nothing;

create trigger activity_categories after insert or update or delete on categories for each row execute function activity_change();

-- +goose Down
drop table categories;
