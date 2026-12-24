# syntax=docker/dockerfile:1.7

FROM --platform=$BUILDPLATFORM node:24.24.0-bookworm-slim@sha256:57701ab7c5e907b8a28c043c4ae5dad66156fc2016bc05602f07d688cf2c0202 AS reader-build
WORKDIR /src
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates clang curl lld python3 tar \
    && rm -rf /var/lib/apt/lists/* \
    && corepack enable
COPY scripts/build-bubble-wasm.sh ./scripts/build-bubble-wasm.sh
COPY scripts/build-reader.sh ./scripts/build-reader.sh
COPY android/app/src/main/jni/core_arena.h \
     android/app/src/main/jni/bubble_detector_core.h \
     android/app/src/main/jni/bubble_detector_core.cpp \
     android/app/src/main/jni/bubble_micro_unet_core.h \
     android/app/src/main/jni/bubble_micro_unet_core.cpp \
     android/app/src/main/jni/bubble_wasm_exports.cpp \
     ./android/app/src/main/jni/
COPY web/reader ./web/reader
COPY internal/httpserver/static/ui/mangaalpha-icon.png ./internal/httpserver/static/ui/mangaalpha-icon.png
COPY internal/httpserver/static/ui/mangaalpha-icon-dark.png ./internal/httpserver/static/ui/mangaalpha-icon-dark.png
RUN mkdir -p internal/httpserver/static/reader_dist \
    && touch internal/httpserver/static/reader_dist/placeholder.txt \
    && bash scripts/build-bubble-wasm.sh \
    && bash scripts/build-reader.sh

FROM --platform=$BUILDPLATFORM golang:1.26.12-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS build
WORKDIR /src
RUN apk add --no-cache ca-certificates tzdata

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY cmd ./cmd
COPY internal ./internal
COPY --from=reader-build /src/internal/httpserver/static/reader_dist ./internal/httpserver/static/reader_dist

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 \
    GOOS=${TARGETOS:-linux} \
    GOARCH=${TARGETARCH:-amd64} \
    go build \
      -buildvcs=false \
      -trimpath \
      -ldflags="-s -w -X github.com/xJogger/fake-komga-115/internal/buildinfo.Version=${VERSION}" \
      -o /out/fake-komga-115 \
      ./cmd/server

FROM alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f

ARG VERSION=dev
LABEL org.opencontainers.image.title="MangaAlpha" \
      org.opencontainers.image.description="Komga-compatible manga server for 115 Open API, Local directories, and WebDAV with built-in bookshelf, reader, and Bangumi metadata" \
      org.opencontainers.image.source="https://github.com/xJogger/MangaAlpha" \
      org.opencontainers.image.url="https://malpha.cc" \
      org.opencontainers.image.licenses="MIT AND MPL-2.0" \
      org.opencontainers.image.version="${VERSION}"

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S fakekomga \
    && adduser -S -D -H -h /nonexistent -G fakekomga -u 10001 fakekomga \
    && mkdir -p /data \
    && chown -R fakekomga:fakekomga /data

COPY --from=build /out/fake-komga-115 /usr/local/bin/fake-komga-115
COPY docs/licenses/pdf /usr/share/licenses/mangaalpha/pdf

ENV FK115_HOST=0.0.0.0 \
    FK115_PORT=25600 \
    FK115_DATA_DIR=/data \
    FK115_OPEN_BROWSER=false

EXPOSE 25600
VOLUME ["/data"]
USER fakekomga

HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
  CMD if [ "$FK115_MODE" = "watch-agent" ]; then fake-komga-115 watch-agent --healthcheck; else wget -qO- "http://127.0.0.1:${FK115_PORT:-25600}/health" >/dev/null; fi || exit 1

ENTRYPOINT ["fake-komga-115"]
