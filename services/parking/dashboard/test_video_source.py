#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
test_video_source.py — переключатель VIDEO_DATA_SOURCE и источники данных видео (video_source.py).

API video-access подменяется httpx.MockTransport; база — синтетическая SQLite той же схемы.
Главная проверка — режимы db и api отдают панели одинаковые данные для одних и тех же заявок.
Тесты режима api пропускаются, если не установлены httpx и attrs (зависимости клиента).

Запуск:
    python -m unittest services/parking/dashboard/test_video_source.py
"""

from __future__ import annotations

import datetime
import json
import os
import sqlite3
import sys
import tempfile
from contextlib import closing
import unittest
from typing import Any
from urllib.parse import parse_qs, urlsplit

HERE = os.path.dirname(os.path.abspath(__file__))
if HERE not in sys.path:
    sys.path.insert(0, HERE)

import video_source as V  # noqa: E402

try:
    import httpx

    V._load_generated()
    HAS_CLIENT = True
except Exception:  # noqa: BLE001 — нет httpx/attrs: тесты режима api пропускаются
    HAS_CLIENT = False

ENV_KEYS = ("VIDEO_DATA_SOURCE", "VIDEO_ACCESS_URL", "PANEL_VIDEO_ACCESS_TOKEN", "PANEL_VIDEO_ACCESS_TIMEOUT")

# Синтетические заявки: (deal_id, mode, status, verdict, reasons, house_id, created_ms, updated_ms)
REQUESTS = [
    (900001, "shadow", "done", "PASS", "", "h0001", 1761980400123, 1761980500000),
    (900002, "shadow", "done", "REVIEW", "owner_mismatch,egrn_not_recognized", "", 1761980401999, 1761980600000),
    (900003, "live", "waiting_documents", "REVIEW", "house_not_found", "h0002", 1761980402000, 1761980700000),
    (900004, "shadow", "checking", "", "", "", 1761980403500, 1761980800000),
]
# (deal_id, step, state, result, mode, started_ms, finished_ms)
ACTIONS = [
    (900001, "requesting_user", "done", "", "shadow", 1761980410001, 1761980410500),
    (900002, "commenting", "done", "todo:1", "shadow", 1761980420002, 1761980420900),
    (900003, "emailing_resident", "started", "", "live", 1761980430003, 0),
]


def iso_ms(ms: int) -> str:
    t = datetime.datetime.fromtimestamp(ms / 1000, tz=datetime.timezone.utc)
    return t.isoformat(timespec="milliseconds").replace("+00:00", "Z")


def make_db(path: str) -> None:
    with closing(sqlite3.connect(path)) as conn, conn:
        conn.execute("""CREATE TABLE requests (deal_id INTEGER PRIMARY KEY, mode TEXT NOT NULL,
            status TEXT NOT NULL, verdict TEXT NOT NULL DEFAULT '', reasons TEXT NOT NULL DEFAULT '',
            house_id TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)""")
        conn.execute("""CREATE TABLE actions (deal_id INTEGER NOT NULL, step TEXT NOT NULL,
            state TEXT NOT NULL, result TEXT NOT NULL DEFAULT '', mode TEXT NOT NULL,
            started_at INTEGER NOT NULL, finished_at INTEGER NOT NULL DEFAULT 0,
            PRIMARY KEY (deal_id, step))""")
        conn.executemany("INSERT INTO requests VALUES (?,?,?,?,?,?,?,?)", REQUESTS)
        conn.executemany("INSERT INTO actions VALUES (?,?,?,?,?,?,?)", ACTIONS)


def api_request(r: tuple) -> dict[str, Any]:
    deal_id, mode, status, verdict, reasons, house, created, updated = r
    out: dict[str, Any] = {"deal_id": deal_id, "form_id": "ipeye_access", "status": status, "mode": mode,
                           "reasons": sorted(x for x in reasons.split(",") if x), "attempts": 0,
                           "created_at": iso_ms(created), "updated_at": iso_ms(updated)}
    if verdict:
        out["verdict"] = verdict
    if house:
        out["house_id"] = house
    return out


def api_journal(a: tuple) -> dict[str, Any]:
    deal_id, step, state, result, mode, started, finished = a
    out: dict[str, Any] = {"deal_id": deal_id, "step": step, "state": state, "mode": mode,
                           "started_at": iso_ms(started)}
    if result:
        out["result"] = result
    if finished:
        out["done_at"] = iso_ms(finished)
    return out


def normalized(rows: list[dict]) -> list[str]:
    """Записи без учёта порядка и порядка кодов причин."""
    out = []
    for r in rows:
        r = dict(r)
        if "reasons" in r:
            r["reasons"] = ",".join(sorted(r["reasons"].split(",")))
        out.append(json.dumps(r, sort_keys=True, ensure_ascii=False))
    return sorted(out)


class EnvMixin(unittest.TestCase):
    def setUp(self) -> None:
        self._saved = {k: os.environ.get(k) for k in ENV_KEYS}
        for k in ENV_KEYS:
            os.environ.pop(k, None)
        fd, self.db_path = tempfile.mkstemp(suffix=".db")
        os.close(fd)
        os.remove(self.db_path)
        make_db(self.db_path)
        self.db = V.VideoDbSource(video_db=self.db_path, shadow_db=self.db_path + ".missing")

    def tearDown(self) -> None:
        for k, v in self._saved.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        os.remove(self.db_path)


class TestSwitch(EnvMixin):

    def test_default_is_db(self) -> None:
        self.assertEqual(V.source(), "db")
        self.assertIsInstance(V.make_source(), V.VideoDbSource)

    def test_unknown_source_is_startup_error(self) -> None:
        os.environ["VIDEO_DATA_SOURCE"] = "sqlite"
        errors, _ = V.check_config(probe=False)
        self.assertEqual(len(errors), 1)
        self.assertIn("VIDEO_DATA_SOURCE", errors[0])

    def test_api_without_token_is_startup_error(self) -> None:
        os.environ["VIDEO_DATA_SOURCE"] = "api"
        errors, _ = V.check_config(probe=False)
        self.assertEqual(len(errors), 1)
        self.assertIn("PANEL_VIDEO_ACCESS_TOKEN", errors[0])

    def test_default_db_path_points_to_video_access(self) -> None:
        src = V.VideoDbSource()
        self.assertTrue(src.video_db.replace("\\", "/").endswith("services/video-access/data/ipeye-access.db"))

    def test_db_formats(self) -> None:
        deals = self.db.deals()
        self.assertEqual([d["deal_id"] for d in deals], [900004, 900003, 900002, 900001])
        self.assertEqual(deals[0]["verdict"], "REVIEW")  # пустой вердикт панель показывает как REVIEW
        self.assertEqual(deals[0]["reasons"], "—")
        self.assertEqual(deals[0]["created_at"], 1761980403)
        self.assertEqual(self.db.status()["stats"], {"total": 4, "pass": 1, "review": 2, "fail": 1})
        self.assertEqual(self.db.journal()[0]["started_at"], 1761980430003)
        detail = self.db.request(900002)
        self.assertEqual([j["step"] for j in detail["journal"]], ["commenting"])
        self.assertIsNone(self.db.request(1))


@unittest.skipUnless(HAS_CLIENT, "нет httpx/attrs — клиент video_access не загружается")
class TestApiSource(EnvMixin):

    def setUp(self) -> None:
        super().setUp()
        os.environ["VIDEO_DATA_SOURCE"] = "api"
        os.environ["VIDEO_ACCESS_URL"] = "http://video.example:8082"
        os.environ["PANEL_VIDEO_ACCESS_TOKEN"] = "example-panel-token"
        self.requests: list[httpx.Request] = []
        self.cycle_status = 202
        self.page_size = 2

    def handler(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        path = request.url.path
        q = parse_qs(urlsplit(str(request.url)).query)
        if request.headers.get("Authorization") != "Bearer example-panel-token":
            return httpx.Response(401, json={"type": "about:blank", "title": "нет", "status": 401,
                                             "code": "unauthorized"})
        if path == "/v1/status":
            by_status: dict[str, int] = {}
            by_verdict: dict[str, int] = {}
            for r in REQUESTS:
                by_status[r[2]] = by_status.get(r[2], 0) + 1
                if r[3]:
                    by_verdict[r[3]] = by_verdict.get(r[3], 0) + 1
            return httpx.Response(200, json={
                "mode": "shadow", "deploy_role": "dev", "requests_by_status": by_status,
                "requests_by_verdict": by_verdict,
                "dependencies": [{"name": "db", "ok": True}, {"name": "bitrix-gateway", "ok": True},
                                 {"name": "ipeye-gateway", "ok": False, "detail": "не отвечает"},
                                 {"name": "documents", "ok": True}]})
        if path == "/v1/requests":
            rows = [r for r in sorted(REQUESTS, key=lambda r: -r[7])
                    if not q.get("verdict") or r[3] == q["verdict"][0]]
            start = int(q.get("cursor", ["0"])[0])
            body: dict[str, Any] = {"items": [api_request(r) for r in rows[start:start + self.page_size]]}
            if start + self.page_size < len(rows):
                body["next_cursor"] = str(start + self.page_size)
            return httpx.Response(200, json=body)
        if path.startswith("/v1/requests/"):
            deal_id = int(path.rsplit("/", 1)[1])
            r = next((r for r in REQUESTS if r[0] == deal_id), None)
            if r is None:
                return httpx.Response(404, json={"type": "about:blank", "title": "нет", "status": 404,
                                                 "code": "request_not_found"})
            return httpx.Response(200, json={**api_request(r),
                                             "journal": [api_journal(a) for a in ACTIONS if a[0] == deal_id]})
        if path == "/v1/journal":
            rows = sorted(ACTIONS, key=lambda a: -a[5])[:int(q.get("limit", ["50"])[0])]
            return httpx.Response(200, json={"items": [api_journal(a) for a in rows]})
        if path == "/v1/cycles" and request.method == "POST":
            if self.cycle_status == 409:
                return httpx.Response(409, json={"type": "about:blank", "title": "идёт", "status": 409,
                                                 "code": "conflict"})
            return httpx.Response(202, json={"queued_at": "2026-11-02T09:00:00Z"})
        return httpx.Response(404, json={"type": "about:blank", "title": "нет", "status": 404, "code": "not_found"})

    def api(self) -> V.VideoApiSource:
        cfg = V.VideoApiConfig.from_env()
        gen = V._load_generated()
        http = gen.AuthenticatedClient(base_url=cfg.url, token=cfg.token)
        http.set_httpx_client(httpx.Client(base_url=cfg.url, transport=httpx.MockTransport(self.handler),
                                           headers={"Authorization": f"Bearer {cfg.token}"}))
        return V.VideoApiSource(cfg, http_client=http)

    def test_deals_same_as_db(self) -> None:
        api = self.api()
        self.assertEqual(normalized(api.deals()), normalized(self.db.deals()))
        self.assertEqual([d["deal_id"] for d in api.deals()], [d["deal_id"] for d in self.db.deals()])
        for verdict in ("PASS", "REVIEW", "FAIL"):
            self.assertEqual(normalized(api.deals(verdict=verdict)), normalized(self.db.deals(verdict=verdict)))
        self.assertEqual(normalized(api.deals(limit=2)), normalized(self.db.deals(limit=2)))
        pages = [r for r in self.requests if r.url.path == "/v1/requests"]
        self.assertTrue(any("cursor" in str(r.url) for r in pages), "все страницы прочитаны")

    def test_journal_same_as_db(self) -> None:
        self.assertEqual(normalized(self.api().journal()), normalized(self.db.journal()))

    def test_request_same_as_db(self) -> None:
        api = self.api()
        for deal_id in (900002, 900003):
            a, d = api.request(deal_id), self.db.request(deal_id)
            self.assertEqual(normalized(a.pop("journal")), normalized(d.pop("journal")))
            self.assertEqual(normalized([a]), normalized([d]))
        self.assertIsNone(api.request(1))

    def test_status_stats_and_dependencies(self) -> None:
        st = self.api().status()
        self.assertTrue(st["online"])
        self.assertEqual(st["mode"], "shadow")
        self.assertEqual(st["stats"], self.db.status()["stats"])
        self.assertFalse(st["subsystems"]["ipeye"]["ok"])
        self.assertEqual(st["subsystems"]["ipeye"]["info"], "не отвечает")
        self.assertNotIn("example-panel-token", json.dumps(st, ensure_ascii=False))

    def test_trigger_cycle(self) -> None:
        res = self.api().trigger_cycle("ui-abc123")
        self.assertTrue(res["ok"])
        req = self.requests[-1]
        self.assertEqual(req.headers["Idempotency-Key"], "panel:cycle:ui-abc123:start")
        self.cycle_status = 409
        res = self.api().trigger_cycle("ui-abc124")
        self.assertFalse(res["ok"])
        self.assertEqual(res["status"], 409)

    def test_idempotency_key_is_safe(self) -> None:
        key = V.cycle_idempotency_key("ui/../?x y")
        self.assertRegex(key, r"^[a-z0-9-]+:[A-Za-z0-9_.:-]+$")

    def test_probe_rejected_token(self) -> None:
        os.environ["PANEL_VIDEO_ACCESS_TOKEN"] = "example-wrong-token"
        level, text = self.api().probe()
        self.assertEqual(level, "error")
        self.assertIn("VIDEO_ACCESS_TOKEN_PANEL", text)
        self.assertNotIn("example-wrong-token", text)

    def test_unreachable_api_degrades_to_empty(self) -> None:
        def down(request: httpx.Request) -> httpx.Response:
            raise httpx.ConnectError("refused", request=request)
        self.handler = down  # type: ignore[method-assign]
        api = self.api()
        self.assertFalse(api.status()["online"])
        self.assertEqual(api.deals(), [])
        self.assertEqual(api.journal(), [])
        self.assertEqual(api.probe()[0], "warn")
        self.assertFalse(api.trigger_cycle("ui-1")["ok"])


if __name__ == "__main__":
    unittest.main()
