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
| `GET /accounts/{id}` | `{user_id,name,phone,disabled,disabled_at,created_at,last_active,sign_in[],roles[],order_count,rider?}`. `disabled` is `null` unless the whole account is disabled, then `{at, by:{id,name}\|null, reason\|null}` from the latest `account.disabled` event (by/reason null when blocked outside the app); it was a boolean before, test `disabled != null`. `rider` only for riders: `{rider_id,access: on\|removed,is_online,last_seen_at,disabled_at\|null,disabled_by:{id,name}\|null}`: that is rider access removal (`rider.access_changed`) and does not make `disabled` non-null, so the app can tell "account disabled" from "rider access removed" |
| `POST /accounts` | `{type: staff\|rider\|admin, name, phone, password, merchant_id?, role?}` -> `{user_id, name, existing, password_kept}`; `name` is the stored name (an existing person keeps theirs, whatever was typed); `existing` means the role was added to a person who already had the phone |
| `POST /accounts/{id}/password` | `{password, reason?}` |
| `POST /accounts/{id}/disable`, `/enable` | `{reason}` required. Disabling also drops the person's admin push tokens |
| `PATCH /accounts/{id}/membership` | `{merchant_id, role, reason?}` |
| `DELETE /accounts/{id}/membership/{merchant_id}` | optional body `{reason}` (stored on `membership.removed`) |
| `POST /accounts/{id}/rider-access` | `{enabled, reason}` required. A disabled rider gets `403 rider_disabled` on `/v1/rider/*` and cannot be assigned |
| `GET /admins` (owner) | `{items:[{user_id,name,phone,role,disabled,added_by,created_at,last_active}]}` |
| `POST /admins` (owner) | `{user_id}` or `{name,phone,password}`, plus `role` |
| `PATCH /admins/{id}` (owner) | `{role, reason?}` |
| `DELETE /admins/{id}` (owner) | optional body `{reason}` (stored on `admin.removed`); drops push tokens |
| `GET /shops`, `GET /shops/{id}` | `{id,name,is_open,cod_cap_unknown,min_order_amount,phone,owner,staff_count,today_sales,today_orders,created_at}`; detail adds `members[]` |
| `POST /shops` | `{name, owner_user_id \| owner_name+owner_phone+owner_password, cod_cap_unknown?, min_order_amount?, is_open?}` |
| `PATCH /shops/{id}` | `{name?, is_open?, cod_cap_unknown?, min_order_amount?, phone?, reason?}` (`phone`: 10 digits, `""` clears; shown to customers) (reason optional, stored on `shop.updated`) |
| `GET /customers/{id}` | `{user_id,name,phone,sign_in,joined_at,blocked,orders,failed_cod,spent,shops:[{merchant_id,shop,trust_level,strikes}],recent_failed[]}` |
| `POST /customers/{id}/shop-trust` | `{merchant_id, trust_level, reset_strikes?, reason}` |
| `GET /blocked?scope=platform\|shop` | `{items:[{user_id,name,phone,merchant_id?,shop?,blocked_at,blocked_by,reason}]}` |
| `GET /orders?status=&stuck=true&merchant_id=&q=&from=&to=` (`q`: "9", "#9", "TZ-9", "#TZ-9", "tz9", "tz-9", any case, spaces allowed, is order number 9 only; other text searches customer name, phone and shop; 5+ digits also search phones) | rows: `{order_id,order_number,merchant_id,shop,customer_name,customer_phone,total,payment,cod_collected,item_count,status,delivery_status,state,state_since,time_unknown,stuck,rider_name,created_at}` |
| `GET /orders/{id}` | row fields plus `customer_id,address,lat,lng,cancel_reason,accepted_at,packing_at,ready_at,cancelled_at,items[],delivery{},actions{assign,fail_delivery,override_delivery,cancel},timeline[]` |
| `POST /orders/{id}/assign` | `{rider_id, reason}` |
| `POST /orders/{id}/fail-delivery` | `{reason: refused\|not_found\|other, note}` |
| `POST /orders/{id}/override-delivery` | `{reason, cod_collected}` |
| `POST /orders/{id}/cancel` | `{reason}` |
| `GET /riders` | `{rider_id,name,phone,status: online\|offline\|disabled,last_seen_at,delivered_today,failed_today,cash_collected_today}` |
| `GET /products?filter=low\|out\|best\|slow&merchant_id=&window=week\|today` (`window` only for `best`, default week; best never lists items with 0 sales in the window) | `{product_id,name,merchant_id,shop,sold_today,sold_week,stock_qty}` |
| `GET /activity` | filters: `kind, actor_id` (by only), `subject_id` (by OR about: actor, entity, shop, or the person named in meta/row ids; "everything by or about this person/shop"), `entity_type, entity_id, merchant_id, action_prefix, q, from, to`, plus comma-separated lists `app=` (customer,merchant,rider,admin,cli,system,db,unknown,migration) and `actor_role=` (customer,shop_owner,shop_staff,rider,admin,platform_owner,system; `shop` and `admin` expand to the pair) |
| `GET /activity/{id}`, `GET /activity/entity/{type}/{id}` | detail is unmasked |
| `GET /analytics/summary?period=today\|week\|month&merchant_id=` | `pending_orders` = orders placed/accepted/packing/ready whose delivery is missing or not delivered/failed/cancelled (delivered orders keep order status `ready`); `{period,range,previous_range,sales,delivered,avg_order,orders,failed_cod,failed_cod_amount,new_customers,trusted_customers: {current,previous}, pending_orders, flagged_customers}` |
| `GET /analytics/hourly`, `/series`, `/shops`, `/flagged` | see `admin_analytics.go` |
| `GET /analytics/riders?period=` | **object**: `{items:[{rider_id,name,is_online,delivered,failed,failure_rate,avg_deliver_sec}], overall:{delivered,failed,failure_rate,avg_deliver_sec}}` |
| `GET /analytics/attention` | `{stuck_orders:[{order_id,order_number,merchant_id,shop,kind: placed\|ready\|arrived,status,since,minutes}], flagged_count, flagged_customers[], login_bursts:[{phone (masked),failures,last_at}]}` |
| `GET /live` | SSE, event `activity`, data `{id,kind,action,entity_type,entity_id,merchant_id}`; resume with `Last-Event-ID` / `?since=` |
| `POST /push-tokens`, `DELETE /push-tokens` | `{token}` |

## Activity entry

`{id, at, kind: event|change, action, actor_id, actor_name, actor_role, actor_role_label, app, merchant_id, entity_type, entity_id, entity_label, summary,
reason?, before?, after?, meta?, changes, direct_change?, details?[], txid}`. `at` is RFC 3339 with offset (the app formats to local time). `actor_role_label`: platform owner, admin, shop owner, shop staff, rider, customer, system. `entity_label`: "#TZ-13", a person's or shop's name, null if the record is gone.

Summaries: event summaries are written at write time and lead with the actor, e.g. "Admin Tester assigned #TZ-13 to Second Rider", "Admin Tester reassigned #TZ-9 from Test Rider to Second Rider", "Admin Tester marked #TZ-10 failed (refused)", "Admin Tester completed #TZ-11 without the code · ₹150 collected", "Admin Tester cancelled #TZ-12", "Admin Tester reset QA Staff's password". Rows written before this change keep their old wording. A reassign is still `delivery.assigned`, with `meta.reassigned: true, reassigned_from` (rider id), `from_name`, `to_name`; a first assign has `meta.to_name` only. Change-row summaries are computed when read (same in feed, detail, order timeline): "Direct database change · Order #TZ-13" when `app` is `db`, else "Order #TZ-13 updated" (created/deleted for insert/delete). `changes` (change rows; null for events) is `[{field,label,before,after}]` for updates only, listing just fields whose value changed (`updated_at` noise dropped; ids shown as names), phones/addresses masked in lists. Order timeline entries carry `actor_role_label` and `changes` too. `txid` is a string; entries of one database
transaction share it. In lists `meta.phone` is masked, in the detail endpoint it is the full 10 digits.

## Auth events (written by `/v1/auth/*`, actor role `system` until the user is known)

- `auth.login_failed`: wrong password, unknown phone, or blocked account on password login. `meta: {phone (full, 10 digits), app, reason}` where `reason` is `invalid_credentials` (unknown phone, no password set, or wrong password) or `account_blocked` (right password, disabled account). No password is ever stored. Written in its own committed transaction. Not written for malformed phones or when the per-phone limiter has already blocked the number.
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
