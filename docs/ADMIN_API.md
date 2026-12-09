# Admin API (final)

Base: `/v1/admin`, all behind a bearer token of a platform admin (`403 not_admin` otherwise). Owner-only routes return
`403 owner_only`. Send `X-Tazafy-App: admin`. Lists use `?cursor=&limit=` (default 50, max 200) and return
`{"items": [...], "next_cursor": "..."}`. Errors: `{"error": {"code", "message"}}`. Phones are masked in lists, full in
detail views. Source of truth for every field is the `json:"..."` tags in `internal/service/admin_*.go`.
Parallel-work notes (file ownership, helpers) are in `ADMIN_API_PARALLEL.md`.

## Endpoints

| Method and path | Notes |
|---|---|
| `GET /me` | `{user_id, name, phone (masked), role: owner\|admin}` |
| `POST /me/password` | `{current, new}` |
| `GET /accounts?type=staff\|rider\|admin\|customer&q=` | `{items:[{user_id,name,phone,disabled,roles:[{type,role,merchant_id,merchant_name,rider_id,disabled}],last_active}], counts:{all,staff,rider,admin,customer}, next_cursor}` |
| `GET /accounts/{id}` | `{user_id,name,phone,disabled,disabled_at,created_at,last_active,sign_in[],roles[],order_count,rider?}` ; `rider` only for riders: `{rider_id,is_online,last_seen_at,disabled_at\|null,disabled_by:{id,name}\|null}` (disabled_by = actor of the latest disabling `rider.access_changed`) |
| `POST /accounts` | `{type: staff\|rider\|admin, name, phone, password, merchant_id?, role?}` -> `{user_id, existing, password_kept}` |
| `POST /accounts/{id}/password` | `{password, reason?}` |
| `POST /accounts/{id}/disable`, `/enable` | `{reason}` required. Disabling also drops the person's admin push tokens |
| `PATCH /accounts/{id}/membership` | `{merchant_id, role, reason?}` |
| `DELETE /accounts/{id}/membership/{merchant_id}` | optional body `{reason}` (stored on `membership.removed`) |
| `POST /accounts/{id}/rider-access` | `{enabled, reason}` required. A disabled rider gets `403 rider_disabled` on `/v1/rider/*` and cannot be assigned |
| `GET /admins` (owner) | `{items:[{user_id,name,phone,role,disabled,added_by,created_at,last_active}]}` |
| `POST /admins` (owner) | `{user_id}` or `{name,phone,password}`, plus `role` |
| `PATCH /admins/{id}` (owner) | `{role, reason?}` |
| `DELETE /admins/{id}` (owner) | optional body `{reason}` (stored on `admin.removed`); drops push tokens |
| `GET /shops`, `GET /shops/{id}` | `{id,name,is_open,cod_cap_unknown,min_order_amount,owner,staff_count,today_sales,today_orders,created_at}`; detail adds `members[]` |
| `POST /shops` | `{name, owner_user_id \| owner_name+owner_phone+owner_password, cod_cap_unknown?, min_order_amount?, is_open?}` |
| `PATCH /shops/{id}` | `{name?, is_open?, cod_cap_unknown?, min_order_amount?, reason?}` (reason optional, stored on `shop.updated`) |
| `GET /customers/{id}` | `{user_id,name,phone,sign_in,joined_at,blocked,orders,failed_cod,spent,shops:[{merchant_id,shop,trust_level,strikes}],recent_failed[]}` |
| `POST /customers/{id}/shop-trust` | `{merchant_id, trust_level, reset_strikes?, reason}` |
| `GET /blocked?scope=platform\|shop` | `{items:[{user_id,name,phone,merchant_id?,shop?,blocked_at,blocked_by,reason}]}` |
| `GET /orders?status=&stuck=true&merchant_id=&q=&from=&to=` | rows: `{order_id,order_number,merchant_id,shop,customer_name,customer_phone,total,payment,cod_collected,item_count,status,delivery_status,state,state_since,time_unknown,stuck,rider_name,created_at}` |
| `GET /orders/{id}` | row fields plus `customer_id,address,lat,lng,cancel_reason,accepted_at,packing_at,ready_at,cancelled_at,items[],delivery{},actions{assign,fail_delivery,override_delivery,cancel},timeline[]` |
| `POST /orders/{id}/assign` | `{rider_id, reason}` |
| `POST /orders/{id}/fail-delivery` | `{reason: refused\|not_found\|other, note}` |
| `POST /orders/{id}/override-delivery` | `{reason, cod_collected}` |
| `POST /orders/{id}/cancel` | `{reason}` |
| `GET /riders` | `{rider_id,name,phone,status: online\|offline\|disabled,last_seen_at,delivered_today,failed_today,cash_collected_today}` |
| `GET /products?filter=low\|out\|best\|slow&merchant_id=` | `{product_id,name,merchant_id,shop,sold_today,sold_week,stock_qty}` |
| `GET /activity` | filters: `kind, actor_id, entity_type, entity_id, merchant_id, action_prefix, q, from, to`, plus comma-separated lists `app=` (customer,merchant,rider,admin,cli,system,db,unknown,migration) and `actor_role=` (customer,shop_owner,shop_staff,rider,admin,platform_owner,system; `shop` and `admin` expand to the pair) |
| `GET /activity/{id}`, `GET /activity/entity/{type}/{id}` | detail is unmasked |
| `GET /analytics/summary?period=today\|week\|month&merchant_id=` | `{period,range,previous_range,sales,delivered,avg_order,orders,failed_cod,failed_cod_amount,new_customers,trusted_customers: {current,previous}, pending_orders, flagged_customers}` |
| `GET /analytics/hourly`, `/series`, `/shops`, `/flagged` | see `admin_analytics.go` |
| `GET /analytics/riders?period=` | **object**: `{items:[{rider_id,name,is_online,delivered,failed,failure_rate,avg_deliver_sec}], overall:{delivered,failed,failure_rate,avg_deliver_sec}}` |
| `GET /analytics/attention` | `{stuck_orders:[{order_id,order_number,merchant_id,shop,kind: placed\|ready\|arrived,status,since,minutes}], flagged_count, flagged_customers[], login_bursts:[{phone (masked),failures,last_at}]}` |
| `GET /live` | SSE, event `activity`, data `{id,kind,action,entity_type,entity_id,merchant_id}`; resume with `Last-Event-ID` / `?since=` |
| `POST /push-tokens`, `DELETE /push-tokens` | `{token}` |

## Activity entry

`{id, at, kind: event|change, action, actor_id, actor_name, actor_role, app, merchant_id, entity_type, entity_id, summary,
reason?, before?, after?, meta?, direct_change?, details?[], txid}`. `txid` is a string; entries of one database
transaction share it. In lists `meta.phone` is masked, in the detail endpoint it is the full 10 digits.

## Auth events (written by `/v1/auth/*`, actor role `system` until the user is known)

- `auth.login_failed`: wrong password, unknown phone, or blocked account on password login. `meta: {phone (full, 10 digits), app, reason: invalid_credentials|account_blocked}`. No password is ever stored. Written in its own committed transaction. Not written for malformed phones or when the per-phone limiter has already blocked the number.
- `auth.login_succeeded`: password and Google sign-in. Actor is the user. `meta: {phone, app, method: password|google}`.
- 5 `auth.login_failed` rows for one phone within 10 minutes show in `login_bursts` and fire one push alert.

## Stuck-order thresholds

One struct, `Service.Stuck` (`placed`/`ready`/`arrived`), filled from `ALERT_STUCK_PLACED`, `ALERT_STUCK_READY`,
`ALERT_STUCK_ARRIVED` (defaults 15m, 20m, 20m). The orders list `stuck` flag, `/analytics/attention` and the alert
engine all read it.

## Named events

`auth.login_succeeded|login_failed`, `account.created|disabled|enabled|password_reset|role_changed`,
`membership.removed`, `rider.access_changed`, `shop.created|updated`, `admin.added|removed|role_changed`,
`customer.trust_changed`, `delivery.assigned|failed|overridden`, `order.cancelled`, `alert.sent|failed`.
