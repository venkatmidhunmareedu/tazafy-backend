# Deploy

The image applies database migrations on start, then runs the API on port 8080. It needs a Postgres database and a
reverse proxy that terminates HTTPS. Do NOT run `migrate seed` in production: it inserts 33 demo products.

## Environment
| Variable | Required | Notes |
|---|---|---|
| `POSTGRES_PASSWORD` | compose only | Letters and digits only (it is embedded in a URL). |
| `APP_DB_PASSWORD` | yes | Password of the limited `tazafy_app` database login the API uses. Letters and digits only. Generate: `openssl rand -hex 24`. `migrate up` sets it on the role. |
| `DATABASE_URL` | Dockerfile-only deploys | The **API's** DSN, as `tazafy_app`: `postgres://tazafy_app:APP_DB_PASSWORD@HOST:5432/DB?sslmode=disable`. The compose file builds this itself. |
| `DATABASE_OWNER_URL` | Dockerfile-only deploys, migrate step only | Owner DSN (`postgres://tazafy:POSTGRES_PASSWORD@HOST:5432/DB?sslmode=disable`). Only the migrate step gets it, never the API. The compose file builds it for the `migrate` service. |
| `JWT_SECRET` | yes | 32+ bytes. Generate: `openssl rand -base64 48`. Changing it signs every user out. |
| `GOOGLE_CLIENT_IDS` | for customer sign-in | The Google OAuth **web** client ID (comma-separated if several). |
| `TRUST_PROXY` | behind a proxy | `true` so rate limits see the real client IP. The compose file sets it. |
| `TZ` | no | Default `Asia/Kolkata`. |
| `ACCESS_TOKEN_TTL`, `REFRESH_TOKEN_TTL`, `ORDER_ACCEPT_TIMEOUT`, `STRIKE_LIMIT`, `CODE_MAX_ATTEMPTS` | no | See `.env.production.example` for defaults. |

## Database roles
- `tazafy` (created by the Postgres image, superuser) is the **owner**: it owns every table and runs migrations. We use it
  instead of a separate owner login so existing production tables need no ownership change.
- `tazafy_app` is what the API and the admin CLI connect as: select/insert/update/delete on business tables, only
  select/insert on `activity_log`; owns nothing, cannot disable triggers. `migrate up` gives it LOGIN and the
  `APP_DB_PASSWORD` password (`/app/migrate roles` does just that step).
- The API container must never hold `DATABASE_OWNER_URL` or `POSTGRES_PASSWORD`. Someone holding the owner or superuser
  credentials can still disable triggers; the guarantee covers the API process only.

## Dokploy
Two ways; pick one.

**A. Compose (database included)** — create a *Compose* service from this repo (compose path `docker-compose.yml`).
Paste `POSTGRES_PASSWORD`, `APP_DB_PASSWORD`, `JWT_SECRET`, `GOOGLE_CLIENT_IDS` into its Environment tab.
The `migrate` service runs first and must exit 0; `api` starts only after that. In Domains, add your domain
for service `api`, container port `8080`, with HTTPS (Let's Encrypt). Deploy.

**B. Application (Dockerfile) + a Dokploy Postgres database** — create a Postgres database in Dokploy, then an
*Application* from this repo with build type Dockerfile. Set `DATABASE_URL` (use the database's internal connection
URL and append `?sslmode=disable`).
1. Migrate step: create a second *Application* from the same repo (Dockerfile) named `tazafy-migrate`, with its run
   command overridden to `/app/migrate up`, env `DATABASE_OWNER_URL` (owner DSN) and `APP_DB_PASSWORD`, and no domain.
   Deploy it and wait for its log to show `tazafy_app login enabled`. Re-deploy it before every API deploy that adds migrations.
2. API: the Application with `DATABASE_URL` as `tazafy_app` (`postgres://tazafy_app:<APP_DB_PASSWORD>@<host>:5432/<db>?sslmode=disable`),
   `JWT_SECRET`, `GOOGLE_CLIENT_IDS`, `TRUST_PROXY=true`, `TZ=Asia/Kolkata`. Do NOT set `DATABASE_OWNER_URL` or the
   owner password on it. Add the domain with container port `8080`. Deploy.

Health check path: `/healthz`.

## Create the shop, owner and rider (once)
Open a terminal in the running `api` container (Dokploy: the service's Terminal tab; plain Docker:
`docker compose exec api sh`) and run:

```sh
/app/admin create-merchant --name "Your Shop Name"          # prints the shop id
echo 'OWNER-PASSWORD' | /app/admin create-staff --phone 9XXXXXXXXX --name "Owner" --merchant-id <SHOP_ID> --role owner
echo 'RIDER-PASSWORD' | /app/admin create-rider --phone 9XXXXXXXXX --name "Rider"
```

Passwords need at least 10 characters. `set-password --phone` changes one later.

Admin app: create the first platform owner once (also how to recover if no owner can sign in). After that, owners add
other admins from the app.

```sh
echo 'ADMIN-PASSWORD' | /app/admin make-admin --phone 9XXXXXXXXX --name "Owner" --role owner
```

## One-time upgrade of the running production database (role split)
Applies to compose deploys (option A); for option B follow the same order using the two Applications.
Nothing here touches data; the only schema changes are migrations 00011-00014 and the role grants.
1. **Back up** (see Backup and restore) and keep the file off the server.
2. **Check statement logging** (`docker compose exec db psql -U tazafy tazafy -c 'show log_statement'`). If it prints
   `ddl`, `mod` or `all`, the `alter role ... password` that `migrate` runs would be written to the Postgres log. Before deploying,
   run `alter system set log_statement = 'none'; select pg_reload_conf();`, and set it back after step 5 if you
   need it. `none` (the image default) needs nothing.
3. In Dokploy, add `APP_DB_PASSWORD` to the Environment tab (`openssl rand -hex 24`). Keep `POSTGRES_PASSWORD` unchanged.
4. Deploy the new commit. Compose runs `migrate` as `tazafy`: it applies the pending migrations (00012 creates `tazafy_app`
   and its grants), sets the `tazafy_app` password, exits 0; then `api` starts with the `tazafy_app` DSN. If `migrate`
   fails, `api` is not started and the old API container keeps running until it is replaced: read the migrate log.
5. **Verify** (Dokploy terminal on `db`, or `docker compose exec db psql -U tazafy tazafy`):
   - `select rolname, rolcanlogin, rolsuper from pg_roles where rolname = 'tazafy_app';` -> `t`, `f`.
   - `select count(*) from pg_tables where schemaname = 'public' and tableowner = 'tazafy_app';` -> 0.
   - `select usename from pg_stat_activity where datname = 'tazafy' and usename is not null group by 1;` -> the API connections are `tazafy_app`.
   - `docker compose exec -e PGPASSWORD="$APP_DB_PASSWORD" db psql -U tazafy_app tazafy -c "update activity_log set app = 'x'"` -> `permission denied`.
   - API container: `docker compose exec api env | grep -c -e DATABASE_OWNER_URL -e POSTGRES_PASSWORD` -> `0`, and `DATABASE_URL` starts with `postgres://tazafy_app:`.
   - `curl https://<your-domain>/healthz` and place a test order; `select count(*) from activity_log;` goes up.
6. **Roll back** (the schema stays at version 14, which the old code tolerates): redeploy the previous commit. Its compose
   file runs the API as `tazafy` and its image migrates with `DATABASE_URL`, which still works. Optionally disable the
   limited login with `alter role tazafy_app nologin;`. To undo schema changes too, run
   `docker compose run --rm migrate /app/migrate down` once per migration, newest first (data in new columns/tables is lost),
   after a fresh backup.

## Check
`curl https://<your-domain>/healthz` returns `{"status":"ok"}`; `/v1/catalog` returns the shop with its products.
The merchant and rider apps hold long-lived Server-Sent Events streams (`/v1/merchant/*/events`, `/v1/rider/events`):
after deploying, place an order and confirm the merchant app shows it immediately. If it only appears after a
refresh, the proxy is buffering responses.

## Plain VM without Dokploy
`cp .env.production.example .env`, fill it in (including `APP_DB_PASSWORD`), `docker compose up -d --build`, and put your own HTTPS reverse proxy
in front of the `api` service (it is not published to the host by default).

## Backup and restore
```sh
docker compose exec -T db pg_dump -U tazafy tazafy | gzip > tazafy-$(date +%F).sql.gz
gunzip -c tazafy-YYYY-MM-DD.sql.gz | docker compose exec -T db psql -U tazafy tazafy
```
With a Dokploy-managed database use Dokploy's backup feature instead.

## Mobile apps
Rebuild the three apps with `EXPO_PUBLIC_API_URL=https://<your-domain>`. Android release builds refuse plain
`http://`, so real users need the HTTPS domain.

## Product photos (added 2026-12-09)

Merchants upload product photos to the API, which stores them as files in `UPLOAD_DIR` (`/data/uploads` in the image).

- **Mount a persistent volume at `/data/uploads`.** `docker-compose.yml` declares one named `uploads`. In Dokploy add a
  volume mount for that path; without it every redeploy deletes all photos while products keep pointing at them.
- Set `PUBLIC_URL` to the API's public https address (e.g. `https://api.example.com`). It is the prefix of the photo
  links saved on products. If left empty the API uses the host of the upload request.
- Include the volume in backups together with the database.
- The reverse proxy must allow request bodies of at least 6 MB on `/v1/merchant/*/uploads/product-image`.

## Admin live updates and push alerts (added 2026-12-09)

- `GET /v1/admin/live` is a long-lived SSE stream for the admin app (same proxy rule as the other streams: no response
  buffering). Each stream holds one dedicated Postgres connection for LISTEN, so a handful of admins is fine; it is
  not drawn from the request pool's idle budget, so keep `max_connections` comfortably above the pool size.
- The API runs a background alert job (`ADMIN_ALERTS=true`, on by default). It checks every `ALERT_INTERVAL` for a
  failed-login burst, a newly flagged customer and stuck orders, and pushes them to registered admin devices through
  `https://exp.host/--/api/v2/push` (the API container needs outbound HTTPS to exp.host). Failed pushes retry every
  minute for `ALERT_RETRY_WINDOW`, then `alert.failed` is logged; delivered ones log `alert.sent`.
- `EXPO_ACCESS_TOKEN` is optional; set it only if you turn on enhanced push security in the Expo project.
- Android needs the FCM service-account key registered with Expo (`eas credentials`) and a development/EAS build of the
  admin app; remote push does not work in Expo Go.
- Alert state lives in memory: a restart re-detects anything not yet logged as `alert.sent`/`alert.failed`.
