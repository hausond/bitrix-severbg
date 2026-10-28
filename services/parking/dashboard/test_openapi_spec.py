#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
test_openapi_spec.py — автоматизированные тесты спецификации OpenAPI 3.1 и служебных эндпоинтов.
(Шаг 6 миграции к целевой архитектуре).
"""

from __future__ import annotations

import json
import os
import re
import sys
import tempfile
import threading
import time
import unittest
import urllib.request
from http.server import ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(HERE, "..", "scripts"))

from app import App, Handler
from store import Store


class TestOpenAPISpecification(unittest.TestCase):
    """Тестирование структуры OpenAPI-спецификации и соответствия стандарту docs/engineering-standards.md §6."""

    @classmethod
    def setUpClass(cls) -> None:
        cls.spec_path = os.path.abspath(os.path.join(HERE, "..", "..", "..", "api", "panel.v1.yaml"))
        if not os.path.isfile(cls.spec_path):
            cls.spec_path = os.path.abspath(os.path.join(HERE, "..", "docs", "openapi", "panel-v1.yaml"))
        with open(cls.spec_path, "r", encoding="utf-8") as f:
            cls.spec_text = f.read()

        # Запуск тестового HTTP-сервера
        fd, cls.db_path = tempfile.mkstemp(suffix=".db")
        os.close(fd)
        cls.app = App(cls.db_path, interval=60, with_plates=False, auto_start_services=False)
        Handler.app = cls.app

        cls.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        cls.port = cls.server.server_port
        cls.server_thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.server_thread.start()

    @classmethod
    def tearDownClass(cls) -> None:
        cls.server.shutdown()
        cls.server.server_close()
        cls.server_thread.join(timeout=2.0)
        cls.app.store.close()
        if os.path.exists(cls.db_path):
            try:
                os.remove(cls.db_path)
            except OSError:
                pass

    def test_openapi_file_exists_and_version(self) -> None:
        """Проверка существования файла и версии OpenAPI 3.1.0."""
        self.assertTrue(os.path.isfile(self.spec_path), f"Файл {self.spec_path} не найден")
        self.assertIn("openapi: 3.1.0", self.spec_text)
        self.assertIn("title: UK Severnii Bereg - Parking & One Dashboard API", self.spec_text)

    def test_security_schemes_defined(self) -> None:
        """Проверка наличия cookieAuth и bearerAuth в components.securitySchemes."""
        self.assertIn("cookieAuth:", self.spec_text)
        self.assertIn("session_id", self.spec_text)
        self.assertIn("bearerAuth:", self.spec_text)
        self.assertIn("scheme: bearer", self.spec_text)

    def test_rfc9457_problem_details_schema(self) -> None:
        """Проверка описания схемы ProblemDetails по RFC 9457 с кодами ошибок docs/engineering-standards.md §6.4."""
        self.assertIn("ProblemDetails:", self.spec_text)
        required_fields = ["type", "title", "status", "code", "detail", "request_id"]
        for field in required_fields:
            self.assertIn(field, self.spec_text, f"Поле {field} отсутствует в ProblemDetails")

        required_codes = [
            "validation_failed",
            "unauthorized",
            "forbidden_by_guard",
            "not_found",
            "conflict",
            "upstream_rate_limited",
            "upstream_unavailable",
            "database_unavailable",
            "outcome_unknown",
            "internal_error",
        ]
        for code in required_codes:
            self.assertIn(code, self.spec_text, f"Код ошибки {code} отсутствует в спецификации")

    def test_required_endpoints_present_in_spec(self) -> None:
        """Проверка покрытия всех ключевых эндпоинтов в спецификации."""
        expected_paths = [
            "/healthz",
            "/readyz",
            "/metrics",
            "/openapi.yaml",
            "/auth/login",
            "/auth/logout",
            "/auth/me",
            "/system/status",
            "/system/audit",
            "/parking/status",
            "/parking/plates",
            "/parking/details",
            "/parking/deals",
            "/parking/requests",
            "/parking/autosync",
            "/parking/sync/trigger",
            "/parking/emergency/stop",
            "/parking/manual-open",
            "/parking/plates/manual",
            "/parking/backups",
            "/parking/backup/trigger",
            "/parking/backup/set",
            "/parking/backup/restore",
            "/parking/backup-download",
            "/parking/backup-imports",
            "/parking/import-download",
            "/video/status",
            "/video/deals",
            "/intercom/devices",
            "/intercom/logs-collect",
        ]
        for path in expected_paths:
            self.assertIn(f"  {path}:", self.spec_text, f"Эндпоинт {path} не задокументирован в paths")

    def test_http_endpoint_metrics(self) -> None:
        """Проверка отдачи метрик в формате Prometheus по GET /metrics."""
        url = f"http://127.0.0.1:{self.port}/metrics"
        req = urllib.request.Request(url)
        with urllib.request.urlopen(req, timeout=3.0) as resp:
            self.assertEqual(resp.status, 200)
            self.assertIn("text/plain", resp.headers.get("Content-Type", ""))
            body = resp.read().decode("utf-8")
            self.assertIn("# HELP parking_cameras_total", body)
            self.assertIn("# TYPE parking_cameras_total gauge", body)
            self.assertIn("parking_cameras_total", body)
            self.assertIn("parking_plates_total", body)
            self.assertIn("parking_autosync_running", body)

    def test_http_endpoint_openapi_yaml(self) -> None:
        """Проверка отдачи файла спецификации по GET /api/v1/openapi.yaml и /docs/openapi.yaml."""
        for path in ("/api/v1/openapi.yaml", "/docs/openapi.yaml"):
            url = f"http://127.0.0.1:{self.port}{path}"
            req = urllib.request.Request(url)
            with urllib.request.urlopen(req, timeout=3.0) as resp:
                self.assertEqual(resp.status, 200)
                self.assertIn("application/yaml", resp.headers.get("Content-Type", ""))
                body = resp.read().decode("utf-8")
                self.assertIn("openapi: 3.1.0", body)
                self.assertIn("UK Severnii Bereg", body)


if __name__ == "__main__":
    unittest.main()
