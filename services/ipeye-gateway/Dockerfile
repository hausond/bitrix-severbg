# syntax=docker/dockerfile:1
# Сборка — из корня репозитория (нужен libs/go):
#   docker build -f services/ipeye-gateway/Dockerfile -t ipeye-gateway .
# Секретов в образе нет: учётная запись ЛК IPEYE, адрес API и токены вызывающих —
# переменные окружения контейнера, база — том /data.

FROM golang:1.22.12-alpine3.21 AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOWORK=off GOTOOLCHAIN=local
COPY libs/go/ libs/go/
COPY services/ipeye-gateway/go.mod services/ipeye-gateway/go.sum services/ipeye-gateway/
RUN cd services/ipeye-gateway && go mod download
COPY services/ipeye-gateway/ services/ipeye-gateway/
ARG VERSION=dev
RUN cd services/ipeye-gateway && \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/ipeye-gateway ./cmd/ipeye-gateway

FROM alpine:3.21.3
RUN apk add --no-cache ca-certificates && \
    addgroup -S -g 10001 gateway && adduser -S -u 10001 -G gateway -H gateway && \
    mkdir -p /data && chown gateway:gateway /data
COPY --from=build /out/ipeye-gateway /usr/local/bin/ipeye-gateway
USER gateway:gateway
ENV IPEYE_GW_ADDR=0.0.0.0:8080 \
    IPEYE_GW_DB_PATH=/data/ipeye-gateway.db \
    IPEYE_GW_WRITE_MODE=off
VOLUME ["/data"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/usr/local/bin/ipeye-gateway", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/ipeye-gateway"]
