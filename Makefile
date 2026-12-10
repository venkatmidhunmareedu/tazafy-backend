DB_URL ?= postgres://tazafy:tazafy@localhost:54329/tazafy?sslmode=disable

.PHONY: db-up db-down migrate seed seed-qa test run admin

DB_CONTAINER ?= tazafy-backend-db-1
DB_VOLUME ?= tazafy-backend_tazafy_pgdata

db-up:
	@docker start $(DB_CONTAINER) >/dev/null 2>&1 || docker run -d --name $(DB_CONTAINER) \
		-e POSTGRES_DB=tazafy -e POSTGRES_USER=tazafy -e POSTGRES_PASSWORD=tazafy \
		-p 54329:5432 -v $(DB_VOLUME):/var/lib/postgresql/data postgres:16 >/dev/null
	@until docker exec $(DB_CONTAINER) pg_isready -U tazafy -d tazafy >/dev/null 2>&1; do sleep 1; done
	@echo "db ready on :54329"

db-down:
	docker stop $(DB_CONTAINER)

migrate:
	DATABASE_OWNER_URL="$(DB_URL)" go run ./cmd/migrate up

seed:
	DATABASE_OWNER_URL="$(DB_URL)" go run ./cmd/migrate seed

# Resets the LOCAL dev database to the fixed QA state (see docs/QA_SEED.md). Refuses non-localhost hosts.
seed-qa:
	DATABASE_OWNER_URL="$(DB_URL)" go run ./cmd/migrate seed-qa

test:
	TEST_DATABASE_URL="$(DB_URL)" go test ./...

run:
	DATABASE_URL="$(DB_URL)" UPLOAD_DIR=./uploads go run ./cmd/api

# usage: make admin ARGS="list-merchants"
admin:
	DATABASE_URL="$(DB_URL)" go run ./cmd/admin $(ARGS)
