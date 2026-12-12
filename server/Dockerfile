# syntax=docker/dockerfile:1.29.0

# ---- web: build the Svelte UI ----
FROM ghcr.io/philippdormann/bun:1.4.5@sha256:939c09aab15b6bf9429ce74656104094a14a6afe5b484e7106253284f2459632 AS web
WORKDIR /src
COPY web/package.json web/bun.lock ./
RUN bun install --frozen-lockfile
COPY web .
RUN bun run build

# ---- build: compile the Go binary with the UI embedded ----
FROM golang:1.27-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /internal/web/dist ./internal/web/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X github.com/philippdormann/umago/server/internal/api.Version=${VERSION}" -o /umago ./cmd/umago

# ---- runtime: binary + CA certificates only ----
FROM alpine:3.25@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc
RUN apk add --no-cache ca-certificates tzdata && apk upgrade --no-cache && adduser -D -u 1000 umago && mkdir -p /data && chown umago:umago /data
COPY --from=build /umago /usr/local/bin/umago
USER umago
VOLUME ["/data"]
EXPOSE 8080
ENV UMAGO_PORT=8080 UMAGO_DATABASE_PATH=/data/umago.db
HEALTHCHECK --interval=30s --timeout=3s CMD-SHELL wget -qO- http://127.0.0.1:${UMAGO_PORT:-8080}/health || exit 1
ENTRYPOINT ["umago"]
