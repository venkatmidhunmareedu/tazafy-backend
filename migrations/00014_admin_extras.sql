-- +goose Up
-- Rider access removed by an admin: dispatch and rider routes reject riders with this set.
alter table riders add column disabled_at timestamptz;

-- Expo push tokens of signed-in admin devices (removed on sign-out or when admin access is removed).
create table admin_push_tokens (
  user_id uuid not null references users (id) on delete cascade,
  token text not null,
  created_at timestamptz not null default now(),
  primary key (user_id, token)
);
create index admin_push_tokens_token_idx on admin_push_tokens (token);

-- +goose Down
drop table admin_push_tokens;
alter table riders drop column disabled_at;
