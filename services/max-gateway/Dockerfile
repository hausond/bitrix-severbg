# syntax=docker/dockerfile:1
# Сборка — из корня репозитория (нужен libs/go):
#   docker build -f services/max-gateway/Dockerfile -t max-gateway .
# Секретов в образе нет: токен бота MAX, id чата и межсервисный токен панели —
# переменные окружения контейнера, база — том /data, сертификаты НУЦ Минцифры —
# публичные и встроены в бинарь (internal/certs).

FROM golang:1.22.12-alpine3.21 AS build
WORKDIR /src
# GOWORK=off: сборка идёт по go.mod сервиса, а не по корневому go.work.
ENV CGO_ENABLED=0 GOWORK=off GOTOOLCHAIN=local
COPY libs/go/ libs/go/
COPY services/max-gateway/go.mod services/max-gateway/go.sum services/max-gateway/
RUN cd services/max-gateway && go mod download
COPY services/max-gateway/ services/max-gateway/
ARG VERSION=dev
RUN cd services/max-gateway && \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/max-gateway ./cmd/max-gateway

FROM alpine:3.21.3
RUN apk add --no-cache ca-certificates && \
    addgroup -S -g 10001 gateway && adduser -S -u 10001 -G gateway -H gateway && \
    mkdir -p /data && chown gateway:gateway /data
COPY --from=build /out/max-gateway /usr/local/bin/max-gateway
USER gateway:gateway
ENV MAX_GW_ADDR=0.0.0.0:8080 \
    MAX_GW_DB_PATH=/data/max-gateway.db \
    MAX_GW_ALERTS_ENABLED=false
VOLUME ["/data"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/usr/local/bin/max-gateway", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/max-gateway"]
