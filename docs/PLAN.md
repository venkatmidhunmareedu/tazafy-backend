# Tazafy backend — plan (DRAFT, awaiting approval)

Status: DRAFT · Date: 2026-12-08 · Mode: startup pilot (see `tazafy/docs/designs/mvp-validation.md`)

## Goal
One Go backend + Postgres serving three separate apps:
`tazafy` (customer, existing), `tazafy-merchant`, `tazafy-rider`.
Multi-merchant in the data model, single merchant (the founder's shop) in the UI.

## Repos (all under ~/Documents/Github/, except the existing customer repo)
| Repo | Location | Role |
|---|---|---|
| tazafy | ~/Documents/tazafy (NOT moved) | Customer app, Expo |
| tazafy-merchant | ~/Documents/Github/tazafy-merchant | Merchant app, Expo |
| tazafy-rider | ~/Documents/Github/tazafy-rider | Rider app, Expo |
| tazafy-backend | ~/Documents/Github/tazafy-backend | Go API + migrations + tests |

Deployment (Oracle VM, Postgres hosting, backups) is out of scope here; owner handles it.

## Stack
- Go 1.27, `net/http` + chi router, `pgx` driver with hand-written queries, `goose` migrations.
  (Revised 2026-12-08: `sqlc` dropped for now — extra build tooling for little gain at this size.)
- Postgres. Money is `numeric(10,2)` in the DB. On the wire it stays rupees as a 2-decimal JSON
  number, matching the customer app's existing types, so the app swap is smaller. All money
  arithmetic happens in Postgres numeric, never in Go floats. (Revised from "integer paise".)
- Saved GPS locations (`addresses`, keyed by user) and `orders.delivery_lat/lng` added in step 2,
  from `tazafy/docs/designs/labeled-gps-locations.md` — the rider app needs a pin to navigate to.
- Local dev DB runs via plain `docker run` (Docker Compose is not installed on the dev machine).
- Realtime: Postgres `LISTEN/NOTIFY` -> Server-Sent Events to merchant and rider apps.
- Tests: Go integration tests against a throwaway Postgres (docker) — port the existing
  `supabase/tests/*.sql` cases (place_order atomicity, idempotency, phone lookup).

## Auth (DECIDED 2026-12-08: trust ladder + delivery code + Google sign-in; no paid SMS)
- **Customer:** Google sign-in (required to place an order; browsing needs none) + phone + name.
  Fixes the current hole where `get_orders_by_phone` returns any phone's orders.
- **Trust ladder, per shop** (`merchant_customers.trust_level`): `unknown -> trusted | blocked`.
  An unknown customer's order needs merchant acceptance (merchant can call first). Trusted
  customers skip the call.
- **Fake cash order controls (owner's biggest concern):** cash cap for unknown customers
  (`merchants.cod_cap_unknown`), one open order at a time while unknown, stock released on
  reject/accept-timeout, strikes on failed deliveries ("refused"/"not found") leading to a
  per-shop block, platform-wide block by owner, rate limits per account and device.
- **Delivery code:** 4-digit code per order, shown in the customer app when out for delivery;
  rider must enter it to mark delivered. Merchant override if the customer can't show it (logged).
- **Merchant / rider staff:** accounts created by the owner (CLI in this repo for v1), phone +
  password (argon2id) -> short-lived access token + rotating refresh token. No self sign-up.
- No WhatsApp Business account exists; WhatsApp/SMS OTP is a later add-on via `auth_identities`.
- Authorization is enforced in the API layer (replaces Supabase RLS). Every query that
  touches orders/products is scoped by `merchant_id` from the caller's membership.

## Schema (changes vs today)
Carry over: `products`, `orders`, `order_items`, `app_errors`.

New:
- `merchants(id, name, is_open, created_at)` — founder's shop is row 1; existing rows backfilled.
- `users(id, phone unique, name, blocked_at, created_at)` — ONE row per person (customer, staff
  and rider alike). No role column: role is derived from the link tables below.
- `auth_identities(id, user_id, provider, subject, secret_hash)` — `google` or `password`.
- `merchant_members(user_id, merchant_id, role)` — owner/staff of a shop.
- `merchant_customers(merchant_id, user_id, trust_level, strikes, trusted_at)` — trust per shop.
- `merchants` also gets `cod_cap_unknown`.
- `riders(id, user_id, is_online, last_lat, last_lng, last_seen_at)`
- `deliveries(id, order_id unique, rider_id, status, failure_reason, assigned_at, picked_up_at, code_verified_at, delivered_at, cod_amount, cod_collected_at)`
- `orders` also gets `customer_id -> users.id`, `delivery_code`, `cancel_reason`.
- `rider_locations(rider_id, lat, lng, at)` — optional breadcrumb, retention-limited.

Altered:
- `products.merchant_id`, `orders.merchant_id` (not null after backfill).
- `orders.order_number` — sequential per merchant.
- `orders.status` split from delivery:
  - Order (merchant-driven): `placed -> accepted -> packing -> ready -> cancelled`
  - Delivery (rider-driven): `assigned -> picked_up -> delivered | failed`
  - Today's `delivered` maps to delivery status; migration converts existing rows.
- One-shop-per-order rule: all items must share the order's `merchant_id`.

## API sketch (v1)
Customer: `GET /v1/shops/default/catalog`, `POST /v1/orders` (idempotency key, same stock-lock
transaction as `place_order`), `GET /v1/orders`, `GET /v1/orders/{id}`.
Merchant: `GET /v1/merchant/orders` (+ `/stream` SSE), `POST /v1/merchant/orders/{id}/status`,
`POST /v1/merchant/orders/{id}/assign`, product CRUD + stock adjust, `POST /v1/merchant/shop/open|close`.
Rider: `POST /v1/rider/online|offline`, `GET /v1/rider/deliveries` (+ `/stream`),
`POST /v1/rider/deliveries/{id}/accept|picked-up|arrived|delivered` (delivered requires COD confirm),
`POST /v1/rider/location`.

## Build order
1. Backend repo scaffold, migrations (port 0001–0007 + new tables), seed, test harness.
2. Auth + catalog + `POST /orders` + order lookup, with ported tests green.
3. **Customer app swap** — replace `src/lib/supabase.ts` data layer with the HTTP API.
   Supabase stays untouched until the swap is verified on a device. Riskiest step.
4. Merchant app: login, live orders (SSE), status changes, inventory, open/closed.
5. Rider app: online toggle, incoming order, navigation hand-off, delivery + COD confirm.

## Deferred (designs exist, not in v1)
Merchant: Ops Overview KPIs, Rider Fleet screen (KYC, surge, geofence), weigh-scale sync, crate-cam, wastage log.
Rider: surge/morning bonuses, challenges, leaderboard, instant cashout, mood rating, auto-dispatch.
Platform: shop discovery/picker, commissions/payouts, merchant onboarding, super-admin, OTP SMS.

## Risks
- Rewriting Supabase's auth/realtime/RLS means the security model is now our code. Needs tests
  for cross-merchant and cross-customer access before any real data goes in.
- Single VM, single Postgres: backups and restore are the owner's job (acknowledged, out of scope).
- Customer-app swap touches a working app that is in front of real customers.

## Open items
- Merchant design colors: DESIGN.md frontmatter (#006a39) vs prose (#1DA45E) conflict. Match
  the customer app's tokens unless told otherwise.
- Rider designs use Google Maps navigation; decide deep-link hand-off vs in-app map.
