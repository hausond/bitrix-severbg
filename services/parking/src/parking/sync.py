"""
sync.py — движок автодобавления: опрос заявок Битрикса и операции с камерами.

Возможности:
  * чтение заявок (новые и СТАРЫЕ — по стадиям/лимиту) из Битрикса;
  * разбор заявки: тип операции (add/remove/change), номер, место, паркинг→камера;
  * выполнение операций с камерой (через actions.apply_op);
  * запуск/остановка (флаг в настройках БД + поток);
  * теневой режим (dry_run — ничего не менять);
  * логирование операций и ошибок (request_log + app_log).

Запуск отдельно (теневой режим по умолчанию):
    python -m parking.sync --once --limit 20 [--dry-run] [--stage all] [--db путь]
"""

from __future__ import annotations

import argparse
import json
import os
import re
import sys
import threading
import time
from typing import Any

from parking.actions import apply_op
from parking.adapters.cameras import CAMERAS
from parking.store import Store
from parking.jsonlog import generate_uuidv7, set_current_request_id, get_current_request_id, log_event
from parking.domain.rules import (
    CATEGORY,
    DONE_STAGES,
    F,
    FAIL_STAGES,
    NEW_STAGE,
    PARK_ADDR,
    PARK_CAMERA,
    REVIEW_STAGE,
    REVIEW_STAGES,
    WON_STAGE,
    _PLATE_RE,
    _SEP_RE,
    can_move_to_won,
    field_list,
    mask_pii,
    normalize_plate,
    ops_for_deal,
    park_name,
    parking_by_address,
    parse_deal,
    split_plates,
    status_for_stage,
    valid_plate,
)

SETTING_AUTORUN = "autosync_enabled"
SETTING_DRYRUN = "autosync_dry_run"
SETTING_INTERVAL = "autosync_interval"


class SyncEngine:
    def __init__(self, store: Store, dry_run: bool = True, interval: int = 60) -> None:
        self.store = store
        self.dry_run = dry_run
        self.interval = interval
        self.stop = threading.Event()
        self.thread: threading.Thread | None = None
        self.store.set_setting(SETTING_DRYRUN, "1" if dry_run else "0")
        self.store.set_setting(SETTING_INTERVAL, str(interval))

    # ---------- чтение заявок ----------
    def _client(self) -> Any:
        """Клиент воронки 1: напрямую или через bitrix-gateway (B24_TRANSPORT)."""
        from parking.adapters.b24_client import make_client
        return make_client()

    def read_deals(self, stages: list[str] | None, limit: int) -> list[dict]:
        """Читает заявки из Битрикса и сохраняет в БД (история)."""
        from parking.adapters.b24_client import B24Error
        cli = self._client()
        try:
            items = cli.list_deal_items(CATEGORY, stages, limit)
        except B24Error as exc:
            self.store.log("error", "b24", f"заявки не прочитаны: {exc}")
            items = []

        out = []
        for it in items:
            p = parse_deal(it)
            p["plates_n"] = len(p["adds"])
            p["removed_n"] = len(p["dels"])
            # ФИО/телефон из контакта сделки (по кэшу, чтобы не дёргать API зря).
            fio, phone = self._contact_meta(cli, p.get("contact_id"))
            p["fio"], p["phone"] = fio, phone
            # Статус — по стадии Битрикса (WON=выполнено, LOSE=ошибка и т.д.).
            p["status"] = status_for_stage(p.get("stage_id", ""))
            self.store.upsert_deal(p)
            out.append(p)
        self.store.log("info", "sync", f"прочитано заявок: {len(out)}")
        return out

    def _contact_meta(self, cli, contact_id) -> tuple[str, str]:
        """ФИО и телефон контакта: из кэша (сутки) или из Битрикса."""
        if not contact_id:
            return "", ""
        cached = self.store.get_contact_cache(int(contact_id))
        if cached is not None:
            return cached["fio"], cached["phone"]
        try:
            info = cli.contact_info(int(contact_id))
        except Exception:  # noqa: BLE001
            return "", ""
        fio, phone = info.get("fio", ""), info.get("phone", "")
        self.store.set_contact_cache(int(contact_id), fio, phone)
        return fio, phone

    # ---------- обработка ----------
    def _ops_for_deal(self, d: dict) -> list[tuple[str, str, str]]:
        """Список операций (op, plate, new_plate) по заявке (делегируется в domain.py)."""
        return ops_for_deal(d.get("adds", []), d.get("dels", []))

    def _halt(self, deal_id: int, reason: str) -> None:
        """Немедленно останавливает автодобавление с указанием причины."""
        self.stop.set()
        self.store.set_setting(SETTING_AUTORUN, "0")
        self.store.set_halt(f"заявка {deal_id}: {reason}")
        self.store.set_deal_status(deal_id, "error")

    def process_deal(self, d: dict) -> dict:
        """Выполняет операции по заявке (по каждому номеру)."""
        if d["op"] == "unknown":
            self.store.set_deal_status(d["deal_id"], "review")
            self.store.log("warn", "sync", f"заявка {d['deal_id']}: нет номера (review)")
            return {"ok": False, "result": "review", "message": "нет номера"}

        if not d["camera_id"]:
            self.store.set_deal_status(d["deal_id"], "review")
            self.store.log("warn", "sync",
                           f"заявка {d['deal_id']}: паркинг {d['park']} не сопоставлен")
            return {"ok": False, "result": "review", "message": "паркинг не сопоставлен"}

        junk = d.get("junk") or []
        if junk:
            # В поле(ях) номера есть посторонний текст-примечание — оператору на проверку.
            self.store.log("warn", "sync",
                           f"заявка {d['deal_id']}: примечание вместо номера: "
                           f"{'; '.join(junk)}")

        ops = self._ops_for_deal(d)
        results = []
        for op, plate, new_plate in ops:
            if self.stop.is_set():          # движок останавливают — прерываемся
                break
            res = apply_op(
                cam_id=d["camera_id"], op=op, plate=plate, new_plate=new_plate,
                place=d["place"], owner=d.get("fio", ""), phone=d.get("phone", ""),
                mode=("shadow" if self.dry_run else "live"),
                store=self.store, deal_id=d["deal_id"], dry_run=self.dry_run,
            )
            results.append(res)
            # В БОЕВОМ режиме ошибка операции — немедленная аварийная остановка.
            if not self.dry_run and not res.get("ok"):
                self._halt(d["deal_id"],
                           f"{op} {plate}: {res.get('message') or 'неизвестная ошибка'}")
                return res

        ok = all(r["ok"] for r in results) if results else False
        # Есть валидные операции, но в полях нашёлся текст-примечание → на проверку.
        if ok and junk:
            status = "review"
        else:
            status = "done" if ok else ("review" if any(r["result"] == "review" for r in results) else "error")

        # В ТЕНЕВОМ режиме заявку НЕ помечаем обработанной: она по-прежнему
        # стоит в очереди C1:NEW и будет реально обработана после включения
        # боевого режима. Меняем статус только при РЕАЛЬНОЙ обработке.
        # Успешную заявку «выполненной» помечает только _move_to_won — после
        # прочитанной стадии и перевода (или подтверждения, что переводить не нужно).
        if not self.dry_run and not ok:
            self.store.set_deal_processed(d["deal_id"], status)
        elif status in ("review", "error"):
            # Даже в теневом режиме важно показать проблему (примечание/ошибка).
            self.store.set_deal_status(d["deal_id"], status)
        elif ok:
            self.store.log("info", "sync",
                           f"заявка {d['deal_id']}: [теневой] проверена, операций {len(results)}; "
                           f"остаётся в очереди (стадию не меняем, в боевом режиме → {WON_STAGE})")

        # Перевод стадии — только в боевом режиме и при успехе всех операций.
        if ok and not self.dry_run and not self._move_to_won(d, results):
            return {"ok": False, "result": "error",
                    "message": f"заявка не переведена в {WON_STAGE} (см. журнал)"}
        return results[0] if results else {"ok": False, "result": "error", "message": "нет операций"}

    def _read_stage(self, cli, deal_id: int) -> str | None:
        """Стадия сделки в Битриксе; None — прочитать не удалось (сеть, шлюз, портал, нет поля)."""
        try:
            g = cli.get_deal(deal_id)
        except Exception as exc:  # noqa: BLE001
            self.store.log("error", "b24", f"заявка {deal_id}: стадия не прочитана: {exc}")
            return None
        http = g.get("_http") or 0
        if g.get("error") or g.get("_conn_error") or http >= 400:
            err = g.get("error_description") or g.get("error") or g.get("_conn_error") or f"HTTP {http}"
            self.store.log("error", "b24", f"заявка {deal_id}: стадия не прочитана: {err}")
            return None
        item = (g.get("result", {}) or {}).get("item", {}) or {}
        stage = item.get("stageId") or item.get("STAGE_ID") or ""
        if not stage:
            self.store.log("error", "b24", f"заявка {deal_id}: в ответе нет стадии сделки")
            return None
        return str(stage)

    def _move_to_won(self, d: dict, results: list[dict]) -> bool:
        """Переводит заявку в C1:WON ровно один раз (защита от повторных писем).

        Письмо жильцу отправляет АВТОМАТИЗАЦИЯ Битрикса при входе в C1:WON.
        Чтобы не отправить его повторно, перед переводом трижды проверяем:
          1) стадия сделки в Битриксе — если уже НЕ C1:NEW, не трогаем;
          2) наш флаг moved_won — если уже переводили, не переводим снова;
          3) перечитываем сделку после перевода и фиксируем результат.

        Стадию прочитать не удалось — заявка НЕ помечается выполненной и не переводится:
        статус «ошибка», она остаётся в очереди и повторится в следующем цикле.
        Возвращает True, если заявка обработана (переведена или переводить не нужно).
        """
        deal_id = d["deal_id"]
        cli = self._client()

        # 1. Сверка с Битриксом и флагами через доменное правило can_move_to_won
        cur_stage = self._read_stage(cli, deal_id)
        if cur_stage is None:
            self.store.set_deal_status(deal_id, "error")
            self.store.log("warn", "sync",
                           f"заявка {deal_id}: перевод в {WON_STAGE} отложен до следующего цикла")
            return False
        already_moved = bool(self.store.deal_flags(deal_id).get("moved_won"))

        allowed, reason = can_move_to_won(cur_stage, already_moved)
        if not allowed:
            if reason == "already_moved":
                self.store.log("warn", "sync",
                               f"заявка {deal_id}: уже переводилась в {WON_STAGE} ранее — "
                               f"повторно НЕ переводим (письмо не дублируем)")
                self.store.set_deal_processed(deal_id, "done", moved_won=True)
                return True
            else:
                self.store.log("warn", "b24",
                               f"заявка {deal_id}: в Битриксе стадия {cur_stage} (не {NEW_STAGE}) — "
                               f"перевод в {WON_STAGE} пропущен (защита от повторного письма)")
                self.store.set_deal_processed(deal_id, "done",
                                              moved_won=(cur_stage == WON_STAGE))
            return True

        # 3. Перевод и фиксация факта отправки письма (с идемпотентным восстановлением при таймауте).
        attempt = int(self.store.deal_flags(deal_id).get("won_attempt") or 1)
        r = cli.update_deal_stage(deal_id, WON_STAGE, attempt=attempt)
        if r.get("error") == "outcome_unknown":
            # Исход неизвестен и стадия не подтвердилась: не повторяем (AGENTS.md §8).
            # Следующий запуск после разбора пойдёт со следующим ключом идемпотентности.
            self.store.bump_won_attempt(deal_id)
        if r.get("error") or r.get("_conn_error") or (r.get("_http") and r.get("_http") >= 400):
            err = (
                r.get("error_description")
                or r.get("error")
                or r.get("_conn_error")
                or f"HTTP {r.get('_http')}"
            )
            self.store.log("error", "b24",
                           f"заявка {deal_id}: стадия не переведена: {err}")
            # Ошибка записи в Битрикс в боевом режиме — аварийная остановка.
            self._halt(deal_id, f"не удалось перевести в {WON_STAGE}: {err}")
            return False
        if r.get("idempotent_recovered"):
            self.store.log("info", "b24",
                           f"заявка {deal_id}: стадия {WON_STAGE} подтверждена через get_deal после таймаута")
        self.store.set_deal_processed(deal_id, "done", moved_won=True)

        # 4. Контрольная сверка: перечитываем сделку и убеждаемся, что стадия
        #    действительно стала C1:WON — это косвенно подтверждает, что
        #    автоматизация Битрикса (и письмо жильцу) сработала.
        g2 = cli.get_deal(deal_id)
        item2 = (g2.get("result", {}) or {}).get("item", {}) or {}
        now_stage = item2.get("stageId") or item2.get("STAGE_ID") or ""
        if now_stage == WON_STAGE:
            self.store.log("info", "b24",
                           f"заявка {deal_id}: подтверждено — стадия {WON_STAGE}; "
                           f"письмо жильцу отправлено автоматизацией Битрикса")
        else:
            self.store.log("warn", "b24",
                           f"заявка {deal_id}: стадия после перевода = {now_stage or '?'} "
                           f"(ожидалось {WON_STAGE}) — проверьте автоматизацию/письмо вручную")
            # Стадия не подтвердилась — не рискуем повторять: останавливаемся.
            self._halt(deal_id,
                       f"стадия не подтверждена после перевода (сейчас {now_stage or '?'})")
            return False
        return True

    def run_once(self, limit: int = 20, stage: str | None = NEW_STAGE) -> dict:
        cycle_id = generate_uuidv7()
        set_current_request_id(cycle_id)
        stages = None if stage == "all" else ([stage] if stage else [NEW_STAGE])
        deals = self.read_deals(stages, limit)
        done = err = rev = 0
        halted = ""
        for d in deals:
            if self.stop.is_set():
                halted = halted or self.store.halt_info().get("reason", "остановлено")
                break
            r = self.process_deal(d)
            if r["ok"]:
                done += 1
            elif r["result"] == "review":
                rev += 1
            else:
                err += 1
        summary = {"read": len(deals), "done": done, "error": err, "review": rev,
                   "dry_run": self.dry_run, "halted": halted}
        self.store.log("info", "sync", f"цикл: {json.dumps(summary, ensure_ascii=False)}")
        return summary

    # ---------- запуск/остановка ----------
    def _loop(self) -> None:
        while not self.stop.is_set():
            try:
                self.run_once(limit=20)
            except Exception as exc:  # noqa: BLE001
                # Непредвиденный сбой в БОЕВОМ режиме — тоже аварийная остановка,
                # чтобы «зависшая» программа не продолжала слать письма/операции.
                if not self.dry_run:
                    self._halt(0, f"сбой цикла: {exc}")
                self.store.log("error", "sync", f"сбой цикла: {exc}")
            if self.stop.is_set():
                break
            self.stop.wait(self.interval)

    def start(self) -> None:
        if self.thread and self.thread.is_alive():
            return
        self.store.clear_halt()          # новый запуск — сбрасываем прошлую причину
        self.stop.clear()
        self.store.set_setting(SETTING_AUTORUN, "1")
        self.thread = threading.Thread(target=self._loop, daemon=True)
        self.thread.start()
        self.store.log("info", "sync",
                       f"автодобавление ВКЛЮЧЕНО ({'теневой' if self.dry_run else 'БОЕВОЙ'} режим)")

    def pause(self, reason: str = "") -> None:
        self.stop.set()
        self.store.set_setting(SETTING_AUTORUN, "0")
        self.store.log("info", "sync",
                       "автодобавление ВЫКЛЮЧЕНО" + (f": {reason}" if reason else ""))

    def is_running(self) -> bool:
        return bool(self.thread and self.thread.is_alive())


def main() -> None:
    for s in (sys.stdout, sys.stderr):
        try:
            s.reconfigure(encoding="utf-8")
        except Exception:  # noqa: BLE001, S110
            pass
    from parking.config import ConfigError, load_settings

    try:
        settings = load_settings()
    except ConfigError as exc:
        log_event("ERROR", f"синхронизация не запущена: {exc}", subsystem="config")
        sys.exit(2)
    ap = argparse.ArgumentParser(description="Движок синхронизации заявок с камерами.")
    ap.add_argument("--db", default=str(settings.database))
    ap.add_argument("--once", action="store_true")
    ap.add_argument("--dry-run", action="store_true", help="теневой режим (по умолчанию)")
    ap.add_argument("--live", action="store_true", help="боевой режим (изменять)")
    ap.add_argument("--limit", type=int, default=20)
    ap.add_argument("--stage", default=NEW_STAGE, help="стадия или all (старые заявки)")
    args = ap.parse_args()

    from parking.adapters.b24_client import check_transport
    errors, warnings = check_transport()
    for w in warnings:
        log_event("WARN", w, subsystem="config")
    if errors:
        for e in errors:
            log_event("ERROR", f"синхронизация не запущена: {e}", subsystem="config")
        sys.exit(2)

    store = Store(args.db)
    eng = SyncEngine(store, dry_run=not args.live)
    if args.once:
        print(json.dumps(eng.run_once(limit=args.limit, stage=args.stage),
                         ensure_ascii=False, indent=2))
    else:
        print("Автодобавление запущено (Ctrl+C — стоп).")
        eng.start()
        try:
            while True:
                time.sleep(1)
        except KeyboardInterrupt:
            eng.pause()


if __name__ == "__main__":
    main()
