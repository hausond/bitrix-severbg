# syntax=docker/dockerfile:1
# Сборка — из корня репозитория (нужны clients/go/*):
#   docker build -f services/video-access/Dockerfile -t video-access .
# Секретов в образе нет: адреса и токены шлюзов и documents — переменные окружения
# контейнера; config.yaml и houses.yaml монтируются в /app, база — том /data.

FROM golang:1.22.12-alpine3.21 AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOWORK=off GOTOOLCHAIN=local
COPY clients/go/bitrix-gateway/ clients/go/bitrix-gateway/
COPY clients/go/documents/ clients/go/documents/
COPY clients/go/ipeye-gateway/ clients/go/ipeye-gateway/
COPY services/video-access/go.mod services/video-access/go.sum services/video-access/
RUN cd services/video-access && go mod download
COPY services/video-access/ services/video-access/
ARG VERSION=dev
RUN cd services/video-access && \
    go build -trimpath -ldflags "-s -w" -o /out/video-access ./cmd/video-access && \
    go build -trimpath -ldflags "-s -w" -o /out/video-access-tools ./cmd/video-access-tools

FROM alpine:3.21.3
RUN addgroup -S -g 10001 app && adduser -S -u 10001 -G app -H app && \
    mkdir -p /data /app/logs && chown app:app /data /app/logs
WORKDIR /app
COPY --from=build /out/video-access /out/video-access-tools /usr/local/bin/
COPY services/video-access/templates/ /app/templates/
USER app:app
# Служебный HTTP — только localhost (проверка в сервисе); HEALTHCHECK идёт изнутри контейнера.
ENV VIDEO_ACCESS_DB_PATH=/data/ipeye-access.db \
    VIDEO_ACCESS_HTTP_ADDR=127.0.0.1:8082
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 \
    CMD ["/usr/local/bin/video-access", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/video-access"]
