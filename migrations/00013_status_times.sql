-- +goose Up
alter table orders
  add column accepted_at timestamptz,
  add column packing_at timestamptz,
  add column ready_at timestamptz,
  add column cancelled_at timestamptz;
alter table deliveries
  add column accepted_at timestamptz,
  add column declined_at timestamptz,
  add column arrived_at timestamptz,
  add column failed_at timestamptz;

alter table deliveries drop constraint deliveries_status_check;
alter table deliveries add constraint deliveries_status_check
  check (status in ('assigned', 'accepted', 'declined', 'picked_up', 'arrived', 'delivered', 'failed', 'cancelled'));

-- Deliveries closed because their order was cancelled are 'cancelled', not 'failed'.
-- Tag the backfill as a migration so the activity log does not show it as a direct database change.
select set_config('app.app', 'migration', true);
update deliveries set status = 'cancelled', failure_reason = null
  where status = 'failed' and failure_reason = 'order_cancelled';

create index orders_created_at_idx on orders (created_at);
create index deliveries_delivered_at_idx on deliveries (delivered_at);
create index deliveries_failed_at_idx on deliveries (failed_at);

-- +goose Down
drop index deliveries_failed_at_idx;
drop index deliveries_delivered_at_idx;
drop index orders_created_at_idx;

select set_config('app.app', 'migration', true);
update deliveries set status = 'failed', failure_reason = 'order_cancelled' where status = 'cancelled';
alter table deliveries drop constraint deliveries_status_check;
alter table deliveries add constraint deliveries_status_check
  check (status in ('assigned', 'accepted', 'declined', 'picked_up', 'arrived', 'delivered', 'failed'));

alter table deliveries
  drop column failed_at,
  drop column arrived_at,
  drop column declined_at,
  drop column accepted_at;
alter table orders
  drop column cancelled_at,
  drop column ready_at,
  drop column packing_at,
  drop column accepted_at;
