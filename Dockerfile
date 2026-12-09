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
# Apply pending migrations, then start the API (migrations are embedded and idempotent).
CMD ["sh", "-c", "/app/migrate up && exec /app/api"]
