# syntax=docker/dockerfile:1
# Сборка — из корня репозитория (нужен libs/go):
#   docker build -f services/bitrix-gateway/Dockerfile -t bitrix-gateway .
# Секретов в образе нет: вебхук и токены — переменные окружения контейнера,
# политики — смонтированный файл /etc/bitrix-gateway/policy.yaml, база — том /data.

FROM golang:1.22.12-alpine3.21 AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOWORK=off GOTOOLCHAIN=local
COPY libs/go/ libs/go/
COPY services/bitrix-gateway/go.mod services/bitrix-gateway/go.sum services/bitrix-gateway/
RUN cd services/bitrix-gateway && go mod download
COPY services/bitrix-gateway/ services/bitrix-gateway/
ARG VERSION=dev
RUN cd services/bitrix-gateway && \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/bitrix-gateway ./cmd/bitrix-gateway

FROM alpine:3.21.3
RUN addgroup -S -g 10001 gateway && adduser -S -u 10001 -G gateway -H gateway && \
    mkdir -p /data /etc/bitrix-gateway && chown gateway:gateway /data
COPY --from=build /out/bitrix-gateway /usr/local/bin/bitrix-gateway
COPY services/bitrix-gateway/policy.example.yaml /etc/bitrix-gateway/policy.yaml
USER gateway:gateway
ENV BITRIX_GW_ADDR=0.0.0.0:8080 \
    BITRIX_GW_DB_PATH=/data/bitrix-gateway.db \
    BITRIX_GW_POLICY_FILE=/etc/bitrix-gateway/policy.yaml
VOLUME ["/data"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/usr/local/bin/bitrix-gateway", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/bitrix-gateway"]
