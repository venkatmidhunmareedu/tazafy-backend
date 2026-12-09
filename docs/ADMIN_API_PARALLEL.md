# Admin API: parallel work guide (T5, T6, T7, T8)

T5a (shared foundation) is done: `/v1/admin` group, `requireAdmin` / `requireOwner`, `GET /v1/admin/me`, `s.event`, shared helpers.
Each task below only ADDS files it owns, plus fills in its own `registerAdmin*` stub. Do not edit `httpapi.go` or another task's files.

## File ownership

| Task | httpapi (handlers + `registerAdmin*`) | service | tests |
|---|---|---|---|
| T5 accounts / shops / admins / activity | `admin_accounts.go`, `admin_shops.go`, `admin_admins.go`, `admin_activity.go` | `admin_accounts.go`, `admin_activity.go` (shops/admin-user code goes in `admin_accounts.go` too) | `admin_accounts_test.go` etc. (httpapi_test) |
| T6 order fixes | `admin_orders.go` | `admin_orders.go` | `admin_orders_test.go` |
| T7 analytics | `admin_analytics.go` | `admin_analytics.go` | `admin_analytics_test.go` |
| T8 SSE + push | `admin_live.go` (SSE, push tokens) | `admin_alerts.go`; hub code under `internal/realtime/` (new files) | `admin_live_test.go` |

If you need a new file, name it `admin_<yourarea>_*.go`. Shared files (`admin_common.go` in both packages, `testkit.go`, `httpapi.go`) are frozen: need a change there? Put the helper in your own file.
Handlers hang off `*API`; register routes inside your `registerAdminX(r chi.Router)`; r is already behind requireUser + requireAdmin. Owner-only: `r.With(a.requireOwner).Post(...)`.
`T6` reuses existing service functions (AssignOrder, FailDelivery, OverrideDelivery, cancelLocked) from admin wrappers.

## Helpers

Service (`internal/service/admin_common.go`):
- `s.event(ctx, tx, Event{Action, EntityType, EntityID, MerchantID, Summary, Reason, Meta}) (id int64, err)` writes the named event in tx and `pg_notify`s `s.AdminChannel()` (= events channel + `_admin`, e.g. `tazafy_orders_admin`) with `AdminNotice{id, kind, action, entity_type, entity_id, merchant_id}` (ids only).
- `RequireReason(reason) (string, error)` trims, rejects empty (`reason_required`) or over 500 runes.
- `MaskPhone(p)` -> `98••••4521`. `EncodeCursor(v)` / `DecodeCursor(c, &v)` for opaque `?cursor=`.
- `s.AdminRole(ctx, uid)`, `s.AdminMe`, `ActorRole(adminRole)`.
- Errors: `ErrNotAdmin`, `ErrOwnerOnly` (403 `owner_only`), `ErrAccountBlocked`, `ErrLastOwner`, `ErrPhoneHasRole`, `ErrInvalidTransition`, `ErrReasonRequired`, `ErrInvalidCursor`.

HTTP (`internal/httpapi/admin_common.go`): `a.requireAdmin`, `a.requireOwner`, `adminRole(r)`, `pageParams(r)` (cursor, limit default 50 max 200), `idParam(r, "id")`, `reasonIn`, plus existing `decode`, `respond`, `writeErr`, `userID(r)`.
Tests: `e.Admin(phone, "admin"|"owner") (id, token)` in testkit; call with `e.DoApp(method, "/v1/admin/...", tok, "admin", body)`.

## Conventions

- Every mutating admin endpoint: service method does `s.tx(ctx, func(tx) ...)`, validates `RequireReason` for destructive actions, does the change, then `s.event(...)` in the same tx. No `s.Pool` writes (guard test fails the build).
- Actor id/role/app come from ctx automatically (`admin` or `platform_owner`; app from `X-Tazafy-App`).
- Authorization matrix (admin vs owner vs self) and `last_owner` are enforced in the service layer, each with a test.
- Lists: cursor paging, phones masked via `MaskPhone`. Tests: one 403 case for non-admin is covered globally; test each rule and each event row.

## Endpoints (all under /v1/admin)

**T5**
- `GET /me` (done) · `POST /me/password` (current + new)
- Accounts: `GET /accounts?type=staff|rider|admin|customer&q=` · `GET /accounts/{user_id}` · `POST /accounts` · `POST /accounts/{id}/password` · `POST /accounts/{id}/disable` (reason) · `POST /accounts/{id}/enable` (reason) · `PATCH /accounts/{id}/membership` · `DELETE /accounts/{id}/membership/{merchant_id}` · `POST /accounts/{id}/rider-access` (enabled, reason)
- Admins (owner only): `GET /admins` · `POST /admins` · `PATCH /admins/{id}` · `DELETE /admins/{id}`
- Shops: `GET /shops` · `GET /shops/{id}` · `POST /shops` · `PATCH /shops/{id}`
- Customers: `GET /customers/{id}` · `GET /blocked?scope=platform|shop`
- Activity: `GET /activity?actor_role=&actor_id=&entity_type=&entity_id=&merchant_id=&action_prefix=&q=&from=&to=` (events plus change rows whose txid has no event; nested details)
- Events: `account.created|disabled|enabled|password_reset|role_changed`, `shop.created|updated`, `admin.added|removed|role_changed`, `customer.blocked|unblocked`

**T6**
- `GET /orders?status=&stuck=true&merchant_id=&q=&from=&to=` · `GET /orders/{id}` (timeline from activity_log)
- `POST /orders/{id}/assign` (rider_id) · `POST /orders/{id}/fail-delivery` (reason) · `POST /orders/{id}/override-delivery` (reason, cod_collected) · `POST /orders/{id}/cancel` (reason)
- `GET /riders` · `GET /products?filter=low|out|best|slow&merchant_id=`
- Events: `delivery.assigned`, `delivery.failed` (by_admin), `delivery.overridden`, `order.cancelled`

**T7**
- `GET /analytics/summary?period=today|week|month&merchant_id=` · `GET /analytics/hourly` · `GET /analytics/attention` · `GET /analytics/riders?period=` (Asia/Kolkata boundaries). Read-only: no events.

**T8**
- Admin SSE stream (ids only, from `s.AdminChannel()`, resume by last activity id) · push token register/unregister (`admin_push_tokens`) · alert sender (Expo push, retry, receipts, prune `DeviceNotRegistered`; no phones or addresses in bodies).
