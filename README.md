# tazafy-backend

Go API + Postgres for Tazafy (customer, merchant and rider apps). Schema, auth, catalog, orders, addresses, merchant and rider APIs, realtime (SSE), admin CLI.

## Prerequisites
Go 1.27+, Docker, make (Docker Compose is not needed).

## Commands
- `make db-up` create/start the `tazafy-backend-db-1` Postgres 16 container (port 54329) and wait until ready
- `make db-down` stop it (named volume `tazafy-backend_tazafy_pgdata` kept)
- `make migrate` apply migrations (`go run ./cmd/migrate down|status` for others)
- `make seed` load the dev merchant and catalog (idempotent)
- `make test` run tests against the local DB (they skip if `TEST_DATABASE_URL` is unset)
- `make run` start the API (needs `JWT_SECRET`, see `.env.example`); `GET /healthz` pings the DB
- `make admin ARGS="..."` staff admin CLI: `list-merchants`, `create-merchant --name`, `create-staff --phone --name --merchant-id --role owner|staff`, `create-rider --phone --name`, `set-password --phone` (password is read from stdin, min 10 chars)

Production deploy: [docs/DEPLOY.md](docs/DEPLOY.md).

Copy `.env.example` for config; every variable is documented there.

## Realtime
`GET /v1/merchant/{mid}/events` and `GET /v1/rider/events` are Server-Sent Events streams (same Bearer auth as the REST routes).
State changes `pg_notify` on `EVENTS_CHANNEL` inside their transaction; one hub per API process `LISTEN`s and fans out.
Streams send `: ping` every 25 s, end when the access token expires, and are closed if the hub loses its Postgres
connection (events are not replayed; clients reconnect and refetch). Single API process only: the hub, rate limiters
and login lockouts are in memory.
`cmd/admin` hides password typing on a terminal; pipe the password in for scripts.
