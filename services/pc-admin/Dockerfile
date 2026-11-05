# syntax=docker/dockerfile:1
# Сборка — из корня репозитория (нужен libs/go):
#   docker build -f services/pc-admin/Dockerfile -t pc-admin .
# Секретов в образе нет: токены вызывающих, пароль SSH и путь к служебному ключу SSH —
# переменные окружения контейнера (файл ключа монтируется снаружи), база — том /data.

FROM golang:1.22.12-alpine3.21 AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOWORK=off GOTOOLCHAIN=local
COPY libs/go/ libs/go/
COPY services/pc-admin/go.mod services/pc-admin/go.sum services/pc-admin/
RUN cd services/pc-admin && go mod download
COPY services/pc-admin/ services/pc-admin/
ARG VERSION=dev
RUN cd services/pc-admin && \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/pc-admin ./cmd/pc-admin

FROM alpine:3.21.3
RUN apk add --no-cache ca-certificates && \
    addgroup -S -g 10001 pcadmin && adduser -S -u 10001 -G pcadmin -H pcadmin && \
    mkdir -p /data && chown pcadmin:pcadmin /data
COPY --from=build /out/pc-admin /usr/local/bin/pc-admin
USER pcadmin:pcadmin
ENV PC_ADMIN_ADDR=0.0.0.0:8080 \
    PC_ADMIN_DB_PATH=/data/pc-admin.db \
    PC_ADMIN_WRITE_MODE=off
VOLUME ["/data"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/usr/local/bin/pc-admin", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/pc-admin"]
