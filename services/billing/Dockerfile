FROM golang:1.22.12-alpine3.21 AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOWORK=off GOTOOLCHAIN=local
COPY libs/go/ libs/go/
COPY clients/go/ipeye-gateway/ clients/go/ipeye-gateway/
COPY services/billing/go.mod services/billing/go.sum services/billing/
RUN cd services/billing && go mod download
COPY services/billing/internal/ services/billing/internal/
COPY services/billing/cmd/ services/billing/cmd/
RUN cd services/billing && go build -trimpath -ldflags="-s -w" -o /out/billing ./cmd/billing

FROM alpine:3.21.3
RUN apk add --no-cache ca-certificates && addgroup -S -g 10001 billing && adduser -S -u 10001 -G billing -H billing && mkdir -p /data && chown billing:billing /data
COPY --from=build /out/billing /usr/local/bin/billing
USER billing:billing
ENV BILLING_ADDR=0.0.0.0:8088 BILLING_DB_PATH=/data/billing.db
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD wget -q -O /dev/null http://127.0.0.1:8088/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/billing"]
