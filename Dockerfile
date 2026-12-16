# syntax=docker/dockerfile:1
FROM node:26-alpine AS frontend
WORKDIR /src

COPY --link package.json package-lock.json ./

RUN --mount=type=cache,target=/root/.npm \
    npm ci

COPY --link vite.config.ts tsconfig.json ./
COPY --link web/ web/
COPY --link internal/ internal/

RUN npx vite build

FROM golang:1.27-alpine AS build
WORKDIR /src

COPY --link go.mod go.sum ./
COPY --link "cmd/" "cmd/"
COPY --link config/ config/
COPY --link internal/ internal/
COPY --link --from=frontend /src/internal/admin/assets/dist internal/admin/assets/dist

ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /tspages "./cmd/tspages"

FROM alpine:3.25
RUN apk add --no-cache ca-certificates \
 && adduser -D -H -u 10001 tspages \
 && install -d -o tspages -g tspages /data /state
COPY --from=build /tspages /usr/local/bin/tspages
USER tspages

ENV TSPAGES_HEALTH_ADDR=":9091"
HEALTHCHECK --interval=10s --timeout=3s --retries=3 \
  CMD wget -qO- http://localhost:9091/healthz || exit 1

VOLUME ["/data", "/state"]
ENTRYPOINT ["tspages"]
