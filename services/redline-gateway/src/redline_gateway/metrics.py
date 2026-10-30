"""Метрики Prometheus для шлюза к камерам Redline (§10.2 стандарта)."""

from __future__ import annotations

from prometheus_client import Counter, Histogram

CAMERA_REQUESTS_TOTAL = Counter(
    "redline_gw_camera_requests_total",
    "Счётчик запросов к камерам Redline",
    ["camera_id", "operation", "result"],
)

CAMERA_REQUEST_DURATION_SECONDS = Histogram(
    "redline_gw_camera_request_duration_seconds",
    "Длительность запросов к камерам Redline в секундах",
    ["camera_id", "operation"],
    buckets=[0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0],
)

LOGINS_TOTAL = Counter(
    "redline_gw_logins_total",
    "Счётчик попыток аутентификации на камерах",
    ["camera_id", "result"],
)

COOLDOWNS_TOTAL = Counter(
    "redline_gw_cooldowns_total",
    "Счётчик активации защитного кулдауна камер",
    ["camera_id"],
)
