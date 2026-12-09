# Deploy

The image applies database migrations on start, then runs the API on port 8080. It needs a Postgres database and a
reverse proxy that terminates HTTPS. Do NOT run `migrate seed` in production: it inserts 33 demo products.

## Environment
| Variable | Required | Notes |
|---|---|---|
| `POSTGRES_PASSWORD` | compose only | Letters and digits only (it is embedded in a URL). |
| `DATABASE_URL` | Dockerfile-only deploys | `postgres://USER:PASSWORD@HOST:5432/DB?sslmode=disable`. The compose file builds this itself. |
| `JWT_SECRET` | yes | 32+ bytes. Generate: `openssl rand -base64 48`. Changing it signs every user out. |
| `GOOGLE_CLIENT_IDS` | for customer sign-in | The Google OAuth **web** client ID (comma-separated if several). |
| `TRUST_PROXY` | behind a proxy | `true` so rate limits see the real client IP. The compose file sets it. |
| `TZ` | no | Default `Asia/Kolkata`. |
| `ACCESS_TOKEN_TTL`, `REFRESH_TOKEN_TTL`, `ORDER_ACCEPT_TIMEOUT`, `STRIKE_LIMIT`, `CODE_MAX_ATTEMPTS` | no | See `.env.production.example` for defaults. |

## Dokploy
Two ways; pick one.

**A. Compose (database included)** — create a *Compose* service from this repo (compose path `docker-compose.yml`).
Paste `POSTGRES_PASSWORD`, `JWT_SECRET`, `GOOGLE_CLIENT_IDS` into its Environment tab. In Domains, add your domain
for service `api`, container port `8080`, with HTTPS (Let's Encrypt). Deploy.

**B. Application (Dockerfile) + a Dokploy Postgres database** — create a Postgres database in Dokploy, then an
*Application* from this repo with build type Dockerfile. Set `DATABASE_URL` (use the database's internal connection
URL and append `?sslmode=disable`), `JWT_SECRET`, `GOOGLE_CLIENT_IDS`, `TRUST_PROXY=true`, `TZ=Asia/Kolkata`.
Add the domain with container port `8080`. Deploy.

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

## Check
`curl https://<your-domain>/healthz` returns `{"status":"ok"}`; `/v1/catalog` returns the shop with its products.
The merchant and rider apps hold long-lived Server-Sent Events streams (`/v1/merchant/*/events`, `/v1/rider/events`):
after deploying, place an order and confirm the merchant app shows it immediately. If it only appears after a
refresh, the proxy is buffering responses.

## Plain VM without Dokploy
`cp .env.production.example .env`, fill it in, `docker compose up -d --build`, and put your own HTTPS reverse proxy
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
