#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
test_services.py — Тесты фоновых служб (services.py) и интеграции с app.py.

Запуск:
    python "services/parking/dashboard/test_services.py"
"""

import os
import sys
import tempfile
import threading
import time
import unittest
import urllib.request
import json
from http.server import ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))
if HERE not in sys.path:
    sys.path.insert(0, HERE)
SCRIPTS = os.path.join(HERE, "..", "scripts")
if SCRIPTS not in sys.path:
    sys.path.insert(0, SCRIPTS)

from services import BackgroundMonitor, BackgroundServices
from app import App, Handler
from store import Store


class TestBackgroundServices(unittest.TestCase):

    def test_monitor_lifecycle(self):
        called = {"cams": 0, "deals": 0}

        def fake_cams():
            called["cams"] += 1

        def fake_deals():
            called["deals"] += 1
            return 1

        logs = []
        monitor = BackgroundMonitor(
            check_cameras_fn=fake_cams,
            refresh_deals_fn=fake_deals,
            interval=1,
            get_setting_fn=lambda k, d: "1" if k == "deals_refresh_sec" else d,
            log_fn=lambda lvl, src, msg: logs.append((lvl, src, msg)),
        )

        self.assertFalse(monitor.is_alive())
        monitor.start()
        self.assertTrue(monitor.is_alive())

        # Дадим отработать 1.2 с
        time.sleep(1.2)
        monitor.stop(timeout=2.0)
        self.assertFalse(monitor.is_alive())

        self.assertGreaterEqual(called["cams"], 1)

    def test_services_coordinator(self):
        class DummyWorker:
            def __init__(self):
                self.started = False
                self.stopped = False
                self.thread = None

            def start(self):
                self.started = True

            def stop(self):
                self.stopped = True

            def is_alive(self):
                return self.started and not self.stopped

        w1 = DummyWorker()
        w2 = DummyWorker()
        coord = BackgroundServices(monitor=w1, scheduler=w2)

        coord.start_all()
        self.assertTrue(w1.started)
        self.assertTrue(w2.started)

        st = coord.status()
        self.assertIn("monitor_alive", st)
        self.assertIn("scheduler_alive", st)

        coord.stop_all()
        self.assertTrue(w1.stopped)
        self.assertTrue(w2.stopped)


class TestAppServerIntegration(unittest.TestCase):

    @classmethod
    def setUpClass(cls):
        # Создаем временную БД
        fd, cls.db_path = tempfile.mkstemp(suffix=".db")
        os.close(fd)

        cls.app = App(cls.db_path, interval=60, with_plates=False, auto_start_services=False)
        Handler.app = cls.app

        # Подбираем свободный порт для теста
        cls.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        cls.port = cls.server.server_port
        cls.server_thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.server_thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()
        if os.path.exists(cls.db_path):
            try:
                os.remove(cls.db_path)
            except Exception:
                pass

    def test_readyz_and_services_status(self):
        url = f"http://127.0.0.1:{self.port}/readyz"
        req = urllib.request.Request(url)
        with urllib.request.urlopen(req, timeout=3) as resp:
            self.assertEqual(resp.status, 200)
            data = json.loads(resp.read().decode("utf-8"))
            self.assertEqual(data.get("status"), "ready")
            self.assertEqual(data.get("service"), "parking-access")
            self.assertEqual(data.get("database"), "ok")
            self.assertIn("services", data)
            self.assertIn("monitor_alive", data["services"])
            self.assertIn("camera_sessions", data)

    def test_healthz(self):
        url = f"http://127.0.0.1:{self.port}/healthz"
        req = urllib.request.Request(url)
        with urllib.request.urlopen(req, timeout=3) as resp:
            self.assertEqual(resp.status, 200)
            data = json.loads(resp.read().decode("utf-8"))
            self.assertEqual(data.get("status"), "ok")

    def test_auth_and_rbac_flow(self):
        import urllib.error
        base = f"http://127.0.0.1:{self.port}"

        # 1. Запрос к защищенному API без сессии -> 401
        with self.assertRaises(urllib.error.HTTPError) as ctx:
            urllib.request.urlopen(f"{base}/api/v1/parking/status", timeout=3)
        self.assertEqual(ctx.exception.code, 401)

        # 2. Вход оператора
        login_body = json.dumps({"login": "operator", "password": "example_operator"}).encode()
        login_req = urllib.request.Request(
            f"{base}/api/v1/auth/login", data=login_body, headers={"Content-Type": "application/json"}
        )
        with urllib.request.urlopen(login_req, timeout=3) as resp:
            self.assertEqual(resp.status, 200)
            cookie = resp.headers.get("Set-Cookie")
            self.assertIn("session_id=", cookie)

        # 3. Доступ оператора к чтению статуса -> 200
        req_status = urllib.request.Request(f"{base}/api/v1/parking/status", headers={"Cookie": cookie})
        with urllib.request.urlopen(req_status, timeout=3) as resp:
            self.assertEqual(resp.status, 200)
            data = json.loads(resp.read().decode())
            self.assertIsInstance(data, list)

        # 4. Попытка оператора вызвать админ-действие -> 403 forbidden_by_guard
        req_admin = urllib.request.Request(f"{base}/api/v1/parking/sync/trigger", data=b"", headers={"Cookie": cookie})
        with self.assertRaises(urllib.error.HTTPError) as ctx:
            urllib.request.urlopen(req_admin, timeout=3)
        self.assertEqual(ctx.exception.code, 403)


if __name__ == "__main__":
    unittest.main()
