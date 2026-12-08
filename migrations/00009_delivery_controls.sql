-- +goose Up
alter table deliveries
  add column code_attempts integer not null default 0 check (code_attempts >= 0),
  add column override_reason text,
  add column overridden_by uuid references users (id);

-- +goose Down
alter table deliveries
  drop column overridden_by,
  drop column override_reason,
  drop column code_attempts;
