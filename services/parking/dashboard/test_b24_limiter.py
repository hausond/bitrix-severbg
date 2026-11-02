#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
test_b24_limiter.py — Тесты Token Bucket Rate Limiter и идемпотентности Битрикс24.

Запуск:
    python "services/parking/dashboard/test_b24_limiter.py"
"""

import os
import sys
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
if HERE not in sys.path:
    sys.path.insert(0, HERE)
SCRIPTS_DIR = os.path.abspath(os.path.join(HERE, "..", "scripts"))
if SCRIPTS_DIR not in sys.path:
    sys.path.insert(0, SCRIPTS_DIR)

from b24_client import B24Client, TokenBucketRateLimiter
from store import Store
import sync as S


class TestTokenBucketLimiter(unittest.TestCase):

    def test_burst_and_rate_enforcement(self):
        # Ограничитель: 2 запроса в секунду, емкость всплеска 2
        limiter = TokenBucketRateLimiter(rate=2.0, capacity=2.0)

        # 1. Первые 2 токена должны быть доступны мгновенно (burst)
        t0 = time.monotonic()
        ok1 = limiter.acquire(1.0, timeout=1.0)
        ok2 = limiter.acquire(1.0, timeout=1.0)
        t_burst = time.monotonic() - t0

        self.assertTrue(ok1)
        self.assertTrue(ok2)
        self.assertLess(t_burst, 0.05, "Первые 2 токена должны выдаваться мгновенно")

        # 2. Третий токен требует ожидания генерации (~0.5 секунды)
        t0 = time.monotonic()
        ok3 = limiter.acquire(1.0, timeout=1.0)
        t_wait = time.monotonic() - t0

        self.assertTrue(ok3)
        self.assertGreaterEqual(t_wait, 0.40, "3-й токен должен ждать ~0.5 с пополнения корзины")

    def test_acquire_timeout(self):
        # Если корзина пуста и таймаут меньше времени пополнения, возвращается False
        limiter = TokenBucketRateLimiter(rate=1.0, capacity=1.0)
        self.assertTrue(limiter.acquire(1.0))
        # Просим токен с таймаутом 0.05 с, когда требуется 1.0 с
        ok = limiter.acquire(1.0, timeout=0.05)
        self.assertFalse(ok)


class TestB24IdempotencyAndWhitelist(unittest.TestCase):

    def setUp(self):
        self.client = B24Client("https://fake-portal.bitrix24.ru/rest/1/webhook/")
        os.environ.pop("B24_WRITE_WHITELIST", None)

    def tearDown(self):
        os.environ.pop("B24_WRITE_WHITELIST", None)

    def test_whitelist_protection(self):
        os.environ["B24_WRITE_WHITELIST"] = "8671,999001"

        # Сделка не в белом списке -> отказ
        res = self.client.update_deal_stage(1234, "C1:WON")
        self.assertEqual(res.get("error"), "forbidden_by_whitelist")
        self.assertIn("1234", res.get("error_description", ""))

        # Сделка в белом списке -> пропускается к вызову
        # (подменяем call фиктивным методом)
        self.client.call = lambda method, params: {"result": True}
        res_ok = self.client.update_deal_stage(8671, "C1:WON")
        self.assertTrue(res_ok.get("result"))

    def test_idempotent_recovery_on_http_504(self):
        deal_id = 8671
        target_stage = "C1:WON"

        # Имитируем:
        # 1. crm.item.update упал по HTTP 504 Gateway Timeout
        # 2. get_deal проверяет состояние и видит, что стадия фактически стала C1:WON
        def fake_call(method, params=None):
            if method == "crm.item.update":
                return {"_http": 504, "error_description": "Gateway Timeout"}
            if method == "crm.item.get":
                return {"result": {"item": {"id": deal_id, "stageId": target_stage}}}
            return {}

        self.client.call = fake_call
        res = self.client.update_deal_stage(deal_id, target_stage, verify_idempotent=True)

        self.assertTrue(res.get("result"))
        self.assertTrue(res.get("idempotent_recovered"))
        self.assertEqual(res.get("stage"), target_stage)

    def test_idempotent_failure_when_not_updated(self):
        deal_id = 8671
        target_stage = "C1:WON"

        # Имитируем:
        # 1. crm.item.update упал с ошибкой таймаута сети
        # 2. get_deal показывает, что сделка осталась в C1:NEW (не применилась)
        def fake_call(method, params=None):
            if method == "crm.item.update":
                return {"_conn_error": "timed out"}
            if method == "crm.item.get":
                return {"result": {"item": {"id": deal_id, "stageId": "C1:NEW"}}}
            return {}

        self.client.call = fake_call
        res = self.client.update_deal_stage(deal_id, target_stage, verify_idempotent=True)

        # Должна вернуться ошибка таймаута, т.к. стадия не подтвердилась
        self.assertIn("_conn_error", res)
        self.assertFalse(res.get("idempotent_recovered", False))


class TestSyncEngineIdempotentIntegration(unittest.TestCase):

    def setUp(self):
        fd, self.db_path = tempfile.mkstemp(suffix=".db")
        os.close(fd)
        self.store = Store(self.db_path)
        self.eng = S.SyncEngine(self.store, dry_run=False)

    def tearDown(self):
        if os.path.exists(self.db_path):
            try:
                os.remove(self.db_path)
            except Exception:
                pass

    def test_sync_engine_handles_idempotent_recovered(self):
        deal_id = 999005
        deal = {
            "deal_id": deal_id,
            "stage_id": "C1:NEW",
            "op": "add",
            "adds": ["P000OH186"],
            "dels": [],
            "junk": [],
            "place": "1",
            "park": "x",
            "camera_id": "cam-mkr17-1",
            "note": "",
            "plate": "P000OH186",
        }

        # Фиктивный клиент:
        # update_deal_stage возвращает idempotent_recovered
        # get_deal подтверждает стадию C1:WON
        class FakeCli:
            def get_deal(self, did):
                return {"result": {"item": {"id": did, "stageId": S.WON_STAGE}}}

            def update_deal_stage(self, did, stage, attempt=1):
                return {"result": True, "idempotent_recovered": True, "stage": stage}

        self.eng._client = lambda: FakeCli()
        self.eng._ops_for_deal = lambda d: [("add", "P000OH186", "")]

        # Подменяем apply_op на успешный
        S.apply_op = lambda **kw: {"ok": True, "result": "ok", "message": "добавлен"}

        res = self.eng.process_deal(deal)
        self.assertTrue(res.get("ok"))

        # Движок не должен был уйти в аварийную остановку
        self.assertFalse(self.eng.stop.is_set())

        # Флаг moved_won должен быть установлен
        flags = self.store.deal_flags(deal_id)
        self.assertEqual(flags.get("moved_won"), 1)


if __name__ == "__main__":
    unittest.main()
