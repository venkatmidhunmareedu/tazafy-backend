-- +goose Up
create table platform_admins (
  user_id uuid primary key references users (id),
  role text not null check (role in ('owner', 'admin')),
  created_by uuid references users (id),
  created_at timestamptz not null default now()
);

-- +goose Down
drop table platform_admins;
