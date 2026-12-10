-- +goose Up
-- The number customers are offered to call; null = none set.
alter table merchants
  add column phone text check (phone ~ '^[6-9][0-9]{9}$');

-- +goose Down
alter table merchants drop column phone;
