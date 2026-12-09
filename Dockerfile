FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN for c in api migrate admin; do \
      CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/$c ./cmd/$c || exit 1; \
    done

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 app \
    && mkdir -p /data/uploads && chown app /data/uploads
# Product photos. Mount a persistent volume here or they are lost on every redeploy.
ENV UPLOAD_DIR=/data/uploads
VOLUME /data/uploads
COPY --from=build /out/ /app/
USER app
EXPOSE 8080
# The API runs with the limited tazafy_app database role only. Migrations are a separate one-shot command from this
# same image, run with the owner credentials: `/app/migrate up` (see docker-compose.yml and docs/DEPLOY.md).
CMD ["/app/api"]
