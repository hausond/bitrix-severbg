#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
test_redline_manager.py — Тесты для RedlineSessionManager (redline_manager.py).

Запуск:
    python "services/parking/dashboard/test_redline_manager.py"
"""

import os
import sys
import threading
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
if HERE not in sys.path:
    sys.path.insert(0, HERE)
SCRIPTS_DIR = os.path.abspath(os.path.join(HERE, "..", "scripts"))
if SCRIPTS_DIR not in sys.path:
    sys.path.insert(0, SCRIPTS_DIR)

from redline_manager import RedlineSessionManager, get_redline_manager


class TestRedlineManager(unittest.TestCase):

    def setUp(self):
        RedlineSessionManager.reset_instance()
        self.mgr = RedlineSessionManager()

    def test_in_memory_session_isolation(self):
        host1 = "11.100.24.18"
        host2 = "11.100.22.81"

        # Записываем сессию для камеры 1
        self.mgr.record_auth_success(host1, token="token_example_cam1", cookie="cookie_cam1")

        # Проверяем, что для камеры 1 данные есть, а для камеры 2 — нет
        sess1 = self.mgr.get_session_data(host1)
        sess2 = self.mgr.get_session_data(host2)

        self.assertEqual(sess1["token"], "token_example_cam1")
        self.assertEqual(sess1["cookie"], "cookie_cam1")
        self.assertIsNone(sess2["token"])
        self.assertIsNone(sess2["cookie"])

        # Очистка камеры 1
        self.mgr.clear_session(host1)
        self.assertIsNone(self.mgr.get_session_data(host1)["token"])

    def test_per_camera_mutex_serialization(self):
        host = "11.100.24.18"
        active_calls = []
        max_concurrent = 0
        lock = threading.Lock()

        def worker(idx: int):
            nonlocal max_concurrent
            with self.mgr.lock_for(host):
                with lock:
                    active_calls.append(idx)
                    if len(active_calls) > max_concurrent:
                        max_concurrent = len(active_calls)
                # Имитация запроса к камере
                time.sleep(0.05)
                with lock:
                    active_calls.remove(idx)

        threads = [threading.Thread(target=worker, args=(i,)) for i in range(5)]
        for t in threads:
            t.start()
        for t in threads:
            t.join()

        # На одном хосте максимальное число параллельных вызовов строго 1
        self.assertEqual(max_concurrent, 1)

    def test_different_cameras_can_run_concurrently(self):
        host1 = "11.100.24.18"
        host2 = "11.100.22.81"
        started_event1 = threading.Event()
        started_event2 = threading.Event()
        both_active = threading.Event()
        active = set()
        lock = threading.Lock()

        def worker1():
            with self.mgr.lock_for(host1):
                with lock:
                    active.add(host1)
                started_event1.set()
                # ждем старта второго
                started_event2.wait(timeout=1.0)
                with lock:
                    if host2 in active:
                        both_active.set()
                time.sleep(0.05)
                with lock:
                    active.remove(host1)

        def worker2():
            started_event1.wait(timeout=1.0)
            with self.mgr.lock_for(host2):
                with lock:
                    active.add(host2)
                started_event2.set()
                time.sleep(0.05)
                with lock:
                    active.remove(host2)

        t1 = threading.Thread(target=worker1)
        t2 = threading.Thread(target=worker2)
        t1.start()
        t2.start()
        t1.join()
        t2.join()

        self.assertTrue(both_active.is_set(), "Разные камеры должны выполняться параллельно")

    def test_ip_ban_guard_and_cooldown(self):
        host = "11.100.14.253"

        # 1. Первая ошибка — кулдаун еще не активен
        self.mgr.record_auth_failure(host, "401 unauthorized attempt 1")
        in_cool, _ = self.mgr.is_in_cooldown(host)
        self.assertFalse(in_cool)

        # 2. Вторая ошибка — включается превентивный кулдаун (защита от бана после 3-й попытки)
        self.mgr.record_auth_failure(host, "401 unauthorized attempt 2")
        in_cool, rem = self.mgr.is_in_cooldown(host)
        self.assertTrue(in_cool)
        self.assertGreater(rem, 0.0)

        # 3. Попытка вызова в кулдауне должна прерываться до сетевого запроса
        cam = {"host": host, "port": 80, "group": 1}
        with self.assertRaises(RuntimeError) as ctx:
            self.mgr.execute_camera_op(cam, "admin", "badpwd", lambda cli: None)
        self.assertIn("во временном защитном кулдауне", str(ctx.exception))

        # 4. Успешный логин (например, после исправления пароля) сбрасывает кулдаун
        self.mgr.record_auth_success(host, "tok_ok", "cookie_ok")
        in_cool, _ = self.mgr.is_in_cooldown(host)
        self.assertFalse(in_cool)

    def test_client_in_memory_session_save(self):
        cam = {"host": "11.100.24.18", "port": 80}
        cli = self.mgr.get_client(cam)

        cli.token = "example_token_123"
        cli.session_cookie = "new_cookie_456"
        cli.save_session()

        # Проверяем, что словарь менеджера обновился
        sess = self.mgr.get_session_data("11.100.24.18")
        self.assertEqual(sess["token"], "example_token_123")
        self.assertEqual(sess["cookie"], "new_cookie_456")


if __name__ == "__main__":
    unittest.main()
