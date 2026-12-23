# syntax=docker/dockerfile:1.29.0

# ---- web: build the Svelte UI ----
FROM ghcr.io/philippdormann/bun:1.5.0@sha256:5cd30cc6ac1e3be50c53166662f3a2959c7d679bb3b8181ea86b4001f5cc60c3 AS web
WORKDIR /src
COPY web/package.json web/bun.lock ./
RUN bun install --frozen-lockfile
COPY web .
RUN bun run build

# ---- build: compile the Go binary with the UI embedded ----
FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /internal/web/dist ./internal/web/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X github.com/philippdormann/umago/server/internal/api.Version=${VERSION}" -o /umago ./cmd/umago

# ---- runtime: binary + CA certificates only ----
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
RUN apk add --no-cache ca-certificates tzdata && apk upgrade --no-cache && adduser -D -u 1000 umago && mkdir -p /data && chown umago:umago /data
COPY --from=build /umago /usr/local/bin/umago
USER umago
VOLUME ["/data"]
EXPOSE 8080
ENV UMAGO_PORT=8080 UMAGO_DATABASE_PATH=/data/umago.db
HEALTHCHECK --interval=30s --timeout=3s CMD wget -qO- http://127.0.0.1:${UMAGO_PORT:-8080}/health || exit 1
ENTRYPOINT ["umago"]
