"""Метрики Prometheus: запросы по пути и статусу, длительность распознавания по движку.

Путь в метке — только из известных маршрутов (остальные — other): без высокой кардинальности.
"""

from prometheus_client import CollectorRegistry, Counter, Histogram, generate_latest

PATHS = frozenset({"/healthz", "/readyz", "/metrics", "/v1/passport", "/v1/ocr", "/v1/pdf/text"})
# Распознавание: от долей секунды (текстовый слой PDF) до минут (фото 12 Мп).
DURATION_BUCKETS = (0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 60, 120, 180, 300)


class Metrics:
    def __init__(self, registry: CollectorRegistry | None = None) -> None:
        self.registry = registry or CollectorRegistry()
        self._requests = Counter(
            "documents_http_requests_total",
            "HTTP-запросы по пути и статусу.",
            ["path", "status"],
            registry=self.registry,
        )
        self._duration = Histogram(
            "documents_recognition_duration_seconds",
            "Длительность распознавания (с чтением файла) по движку.",
            ["engine"],
            buckets=DURATION_BUCKETS,
            registry=self.registry,
        )

    def observe_request(self, path: str, status: int) -> None:
        self._requests.labels(path if path in PATHS else "other", str(status)).inc()

    def observe_recognition(self, engine: str, seconds: float) -> None:
        self._duration.labels(engine).observe(seconds)

    def render(self) -> bytes:
        return generate_latest(self.registry)
