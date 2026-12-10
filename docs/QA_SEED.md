# QA seed

`make seed-qa` resets the LOCAL dev database to one exact state so UI (Maestro) flows start identical every run.

    make seed-qa     # DATABASE_OWNER_URL="$(DB_URL)" go run ./cmd/migrate seed-qa

## Guard

It refuses to run unless every host in the database URL is `localhost` or `127.0.0.1` (checked on the parsed URL,
including `host=` overrides and fallback hosts), before opening any connection. It uses the owner role
(`DATABASE_OWNER_URL`, else `DATABASE_URL`).

## What it does

1. Runs migrations up.
2. In one transaction: disables `append_only_activity_log_truncate`, truncates every table (except goose's version
   table) with `restart identity cascade`, re-enables the trigger, and fails if any `append_only_*` trigger on
   `activity_log` is not enabled. Nothing else sees the disabled trigger, and a failure rolls it back.
3. In one transaction tagged `app.app = cli`, `app.actor_role = system`, inserts the fixtures below.

Running it twice gives the same order numbers, states and counts (only generated ids and timestamps move).

## Accounts

| Role | Name | Phone | Password |
|---|---|---|---|
| Platform owner | Admin Tester | 9000000099 | `qa-admin-pass-01` |
| Platform admin | QA Admin | 9000000052 | `qa-admin-pass-02` |
| Shop owner (both shops) | Test Owner | 9000000001 | `qa-owner-pass-01` |
| Shop staff (Tazafy Store) | QA Staff | 9000000051 | `qa-staff-pass-01` |
| Rider, online | Test Rider | 9000000097 | `qa-rider-pass-01` |
| Rider, online | Second Rider | 9000000098 | `qa-rider-pass-02` |
| Rider, offline | Off Rider | 9000000096 | `qa-rider-pass-03` |
| Customer, 1 strike at Tazafy Store | Asha Customer | 9000000011 | none (Google sign-in) |
| Customer, blocked at Tazafy Store | Ravi Customer | 9000000012 | none (Google sign-in) |

Source of truth: `internal/qaseed/fixtures.go`.

## Data

- Shops: "Tazafy Store" (open, COD limit 500, min order 0) and "QA Shop Two" (closed), both owned by Test Owner.
- Products (Tazafy Store): Milk 40, Bread 25, Eggs 3 (low), Bananas 0 (out), Basmati Rice 12, Tomatoes 30.
- Each customer has one address. Orders are in IST-aware relative time (now minus x).

| # | Customer | State |
|---|---|---|
| 1 | Asha | delivered today, COD collected (Test Rider) |
| 2 | Ravi | delivered yesterday evening, COD collected (Second Rider) |
| 3 | Asha | cancelled |
| 4 | Asha | delivery failed, refused (Test Rider) |
| 5 | Ravi | ready, delivery assigned to Test Rider (reassign) |
| 6 | Asha | ready, picked up 12 min ago (mark failed) |
| 7 | Ravi | ready, arrived 22 min ago (stuck, override) |
| 8 | Asha | placed 30 min ago (stuck, cancel) |
| 9 | Ravi | ready, no delivery (assign) |
| 10 | Asha | packing 5 min ago (normal) |

Orders keep status `ready` after delivery; the delivery row carries the outcome. Open orders (`pending_orders`) = 6.
Activity feed: trigger change rows for every insert, plus a shop-owner sign-in, a failed sign-in for 9000000099
(`meta.reason = invalid_credentials`), an admin sign-in and a `delivery.assigned` event.
