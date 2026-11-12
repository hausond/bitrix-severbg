"""Сборка сервиса parking: база, воркер воронки 1, монитор камер, бэкапы, отчёты.

Здесь — то, что раньше делала парковочная часть `App` панели (прежний монолит `dashboard/app.py`, удалён): методы
вызывает HTTP API (api/routes.py), сами по себе они от HTTP не зависят.
"""

from __future__ import annotations

import json
import threading
import time
from pathlib import Path
from typing import Any

from parking import backups
from parking.adapters.cameras import api_plates, api_plates_details, camera_creds, check_camera
from parking.adapters.redline_gateway import gateway_camera_sessions, is_gateway_mode
from parking.adapters.redline_manager import get_redline_manager
from parking.domain.registry import CAMERAS
from parking.monitor import BackgroundMonitor, BackgroundServices
from parking.store import Store
from parking.sync import SyncEngine

# Кэш статистики продаж, с (как в прежней панели).
SALES_CACHE_SEC = 1800


class CameraError(Exception):
    """Камера (или шлюз камер) не ответила: ничего не записано."""


def cam_by_id(cam_id: str) -> dict[str, Any] | None:
    for c in CAMERAS:
        if c["id"] == cam_id:
            return c
    return None


class ParkingService:
    def __init__(
        self,
        db_path: str | Path,
        interval: int = 60,
        with_plates: bool = False,
        force_dry_run: bool = True,
    ) -> None:
        self.store = Store(db_path)
        self.interval = interval
        self.with_plates = with_plates
        self.force_dry_run = force_dry_run
        self.lock = threading.Lock()
        self._engine: SyncEngine | None = None
        self._engine_lock = threading.Lock()
        self.last_deals_refresh = 0.0
        self.scheduler = backups.Scheduler(self.store)
        self._sales_recalc_lock = threading.Lock()
        self._sales_recalc_active: set[str] = set()
        if self.store.get_setting("backup_dir", "") == "":
            self.store.set_setting("backup_dir", backups.DEFAULT_BACKUP_DIR)
        if self.store.get_setting("backup_keep", "") == "":
            self.store.set_setting("backup_keep", "10")
        if self.store.get_setting("backup_templates_dir", "") == "":
            self.store.set_setting("backup_templates_dir", backups.DEFAULT_TEMPLATES_DIR)
        # Принудительный теневой режим при force_dry_run (PARKING_DRY_RUN=true)
        if self.force_dry_run:
            self.store.set_setting("autosync_dry_run", "1")
            self.store.set_setting("autosync_enabled", "1")
        else:
            self.store.set_setting("autosync_enabled", "0")
            if self.store.get_setting("autosync_dry_run", "") == "":
                self.store.set_setting("autosync_dry_run", "1")

        self.monitor = BackgroundMonitor(
            check_cameras_fn=lambda: self.check_all(audit=False),
            refresh_deals_fn=self.refresh_deals,
            is_sync_running_fn=self.engine_is_running,
            get_setting_fn=self.store.get_setting,
            log_fn=self._log,
            interval=interval,
        )
        self.services = BackgroundServices(monitor=self.monitor, scheduler=self.scheduler)

    def _log(self, level: str, source: str, message: str) -> None:
        self.store.log(level, source, message)

    # ---------- жизненный цикл ----------
    def start_background(self) -> None:
        self.services.start_all()
        if self.store.get_setting("autosync_enabled", "0") == "1":
            self.engine().start()

    def stop(self) -> None:
        eng = self._engine
        if eng is not None and eng.is_running():
            eng.pause("остановка сервиса")
        self.services.stop_all()

    # ---------- камеры ----------
    def check_all(self, audit: bool = True) -> list[dict[str, Any]]:
        if audit:
            self.store.log("info", "ui", "проверка камер запущена")
        out = []
        if is_gateway_mode():
            from parking.adapters.redline_gateway import gateway_list_cameras, gateway_api_plates

            gw_cams = {c.get("id"): c for c in gateway_list_cameras()}
            with self.lock:
                for cam in CAMERAS:
                    cid = cam["id"]
                    gw = gw_cams.get(cid, {})
                    tcp_ok = bool(gw.get("tcp_ok", gw.get("is_online", False)))
                    tcp_ms = gw.get("tcp_ms")
                    http_ok = bool(gw.get("http_ok", gw.get("is_online", False)))
                    site_version = str(gw.get("site_version", ""))
                    err = str(gw.get("error", ""))
                    if not gw:
                        err = "шлюз redline-gateway не вернул статус камеры"
                        tcp_ok = False
                        http_ok = False
                    plates: list[str] | None = None
                    if self.with_plates and http_ok:
                        plates, perr = gateway_api_plates(cid, cam.get("group", 1))
                        if perr and not err:
                            err = perr
                    res = {
                        "camera_id": cid,
                        "name": cam["name"],
                        "park": cam["park"],
                        "host": cam["host"],
                        "icmp_ok": tcp_ok,
                        "icmp_ms": tcp_ms,
                        "tcp_ok": tcp_ok,
                        "tcp_ms": tcp_ms,
                        "http_ok": http_ok,
                        "site_version": site_version,
                        "plates_count": (len(plates) if plates is not None else None),
                        "plates": plates,
                        "error": err,
                    }
                    self.store.add_check(
                        camera_id=cid,
                        host=cam["host"],
                        ping_ok=tcp_ok,
                        ping_ms=tcp_ms,
                        http_ok=http_ok,
                        site_version=site_version,
                        plates_count=res["plates_count"],
                        error=err,
                    )
                    if plates is not None:
                        self.store.save_plates(cid, plates)
                    out.append(res)
            return out

        with self.lock:
            for cam in CAMERAS:
                res = check_camera(cam, with_plates=self.with_plates)
                self.store.add_check(
                    camera_id=res["camera_id"],
                    host=res["host"],
                    ping_ok=res["tcp_ok"],
                    ping_ms=res["tcp_ms"],
                    http_ok=res["http_ok"],
                    site_version=res["site_version"],
                    plates_count=res["plates_count"],
                    error=res["error"],
                )
                if res.get("plates") is not None:
                    self.store.save_plates(res["camera_id"], res["plates"])
                out.append(res)
        return out

    def camera_sessions(self) -> dict[str, dict[str, Any]]:
        """Сессии камер по camera_id: из redline-gateway или из менеджера сессий процесса."""
        if is_gateway_mode():
            return gateway_camera_sessions()
        stats = get_redline_manager().stats()
        out = {}
        for cam in CAMERAS:
            st = stats.get(cam["host"])
            if st is None:
                continue
            out[cam["id"]] = {
                "has_session": bool(st.get("has_token") or st.get("has_cookie")),
                "in_cooldown": bool(st.get("in_cooldown")),
                "cooldown_remaining_seconds": float(st.get("cooldown_remaining_sec") or 0),
                "failed_login_attempts": int(st.get("failed_attempts") or 0),
            }
        return out

    def status(self, with_sessions: bool = True) -> list[dict[str, Any]]:
        sessions = self.camera_sessions() if with_sessions else {}
        out = []
        for cam in CAMERAS:
            last = self.store.last_check(cam["id"]) or {}
            snap = self.store.get_plates(cam["id"]) or {}
            row = {
                "id": cam["id"],
                "name": cam["name"],
                "park": cam["park"],
                "host": cam["host"],
                "group": cam["group"],
                "last_ts": last.get("ts"),
                "ping_ok": bool(last.get("ping_ok")),
                "ping_ms": last.get("ping_ms"),
                "http_ok": bool(last.get("http_ok")),
                "site_version": last.get("site_version") or "",
                "plates_count": last.get("plates_count"),
                "plates_ts": snap.get("ts"),
                "uptime_24h": self.store.uptime_pct(cam["id"], 24),
                "error": last.get("error") or "",
            }
            if cam["id"] in sessions:
                row["session"] = sessions[cam["id"]]
            out.append(row)
        return out

    def load_details(self, cam_id: str) -> dict[str, Any]:
        """Перечитывает номера и детали с камеры в кэш. Камера не ответила — CameraError."""
        cam = cam_by_id(cam_id)
        if not cam:
            raise KeyError(cam_id)
        user, pwd, session = camera_creds(cam)
        group = cam.get("group", 1)
        ids, err = api_plates(
            cam["host"], cam.get("port", 80), group, user, pwd, session_path=session, camera_id=cam_id
        )
        if err:
            raise CameraError(err)
        details, err = api_plates_details(
            cam["host"], cam.get("port", 80), group, ids or [], user, pwd, session_path=session, camera_id=cam_id
        )
        if err:
            raise CameraError(err)
        self.store.save_details(cam_id, details or [])
        return {"camera_id": cam_id, "count": len(details or [])}

    # ---------- автодобавление ----------
    def engine(self) -> SyncEngine:
        with self._engine_lock:
            if self._engine is None:
                dry = self.store.get_setting("autosync_dry_run", "1") == "1"
                iv = int(self.store.get_setting("autosync_interval", str(self.interval)))
                self._engine = SyncEngine(self.store, dry_run=dry, interval=iv)
            return self._engine

    def engine_is_running(self) -> bool:
        """Работает ли автодобавление (оно само читает заявки — не дублируем)."""
        eng = self._engine
        return bool(eng and eng.is_running())

    def refresh_deals(self) -> int:
        """Тихое чтение заявок из Битрикса (ТОЛЬКО чтение, без обработки)."""
        try:
            deals = self.engine().read_deals(None, 200)
            self.last_deals_refresh = time.time()
            self.store.log("info", "sync", f"автообновление заявок: прочитано {len(deals)}")
            return len(deals)
        except Exception as exc:
            self.store.log("warn", "sync", f"автообновление заявок не удалось: {exc}")
            return 0

    def autosync_state(self) -> dict[str, Any]:
        eng = self.engine()
        halt = self.store.halt_info()
        return {
            "running": eng.is_running(),
            "dry_run": eng.dry_run,
            "interval": eng.interval,
            "halt_reason": halt.get("reason", ""),
            "halt_time": halt.get("time", ""),
        }

    def autosync_set(self, dry_run: bool | None = None, interval: int | None = None) -> dict[str, Any]:
        eng = self.engine()
        if dry_run is not None:
            if self.force_dry_run and not dry_run:
                self.store.log("warn", "ui", "попытка включить боевой режим заблокирована: PARKING_DRY_RUN=true")
                dry_run = True
            if eng.dry_run != dry_run:
                self.store.log("info", "ui", f"режим изменён: {'теневой' if dry_run else 'БОЕВОЙ'}")
            eng.dry_run = dry_run
            self.store.set_setting("autosync_dry_run", "1" if dry_run else "0")
        if interval:
            if eng.interval != interval:
                self.store.log("info", "ui", f"интервал изменён: {interval} с")
            eng.interval = interval
            self.store.set_setting("autosync_interval", str(interval))
        return self.autosync_state()

    def autosync_start(self) -> dict[str, Any]:
        self.engine().start()
        return self.autosync_state()

    def autosync_stop(self) -> dict[str, Any]:
        self.engine().pause()
        return self.autosync_state()

    def autosync_clear_halt(self) -> dict[str, Any]:
        self.store.clear_halt()
        self.store.log("info", "ui", "причина остановки сброшена")
        return self.autosync_state()

    def autosync_run_once(self, limit: int = 50, stage: str = "C1:NEW") -> dict[str, Any]:
        eng = self.engine()
        self.store.log("info", "ui", f"запущен прогон очереди ({'теневой' if eng.dry_run else 'БОЕВОЙ'})")
        return eng.run_once(limit=limit, stage=stage)

    def autosync_read_all(self) -> dict[str, Any]:
        self.store.log("info", "ui", "запрошено чтение всех заявок воронки")
        deals = self.engine().read_deals(None, 200)
        self.store.log("info", "ui", f"прочитано заявок (история): {len(deals)}")
        return {"read": len(deals)}

    # ---------- бэкапы ----------
    def backup_state(self) -> dict[str, Any]:
        return self.scheduler.state()

    def backup_run(self) -> dict[str, Any]:
        return backups.make_backup(self.store)

    def backup_list(self) -> list[dict[str, Any]]:
        return backups.list_backups(self.store.get_setting("backup_dir", ""))

    def backup_set(
        self,
        dir_: str | None,
        time_: str | None,
        enabled: bool | None,
        keep: int | None = None,
        templates: str | None = None,
    ) -> dict[str, Any]:
        if dir_:
            self.store.set_setting("backup_dir", dir_)
        if time_:
            self.store.set_setting("backup_time", time_)
        if enabled is not None:
            self.store.set_setting("backup_enabled", "1" if enabled else "0")
        if keep is not None:
            self.store.set_setting("backup_keep", str(max(0, keep)))
        if templates:
            self.store.set_setting("backup_templates_dir", templates)
        return self.backup_state()

    def backup_upload(self, filename: str, data: bytes) -> dict[str, Any]:
        """Сохраняет загруженный извне файл бэкапа для последующего восстановления."""
        res = backups.save_uploaded(self.store, filename, data)
        self.store.log("info", "backup",
                       f"загружен внешний бэкап {res.get('file', '')} "
                       f"({res.get('cameras', 0)} камер)" if res.get("ok")
                       else f"загрузка бэкапа отклонена: {res.get('error', '')}")
        return res

    def backup_file(self, file_name: str) -> Path | None:
        path = Path(self.store.get_setting("backup_dir", "")) / Path(file_name).name
        return path if path.is_file() else None

    def backup_restore(
        self, file_name: str, camera_id: str | None, remove_extra: bool, dry_run: bool
    ) -> dict[str, Any] | None:
        path = self.backup_file(file_name)
        if path is None:
            return None
        return backups.restore_backup(self.store, str(path), camera_id, remove_extra=remove_extra, dry_run=dry_run)

    def backup_restore_groups(
        self, file_name: str, camera_id: str | None, dry_run: bool
    ) -> dict[str, Any] | None:
        """Восстановление конфигурации доступа (групп) из бекапа."""
        path = self.backup_file(file_name)
        if path is None:
            return None
        return backups.restore_groups(self.store, str(path), camera_id, dry_run=dry_run)

    def import_dir(self) -> str:
        return backups.templates_dir(self.store)

    def import_files(self) -> list[dict[str, Any]]:
        return backups.list_import_files(self.store)

    def import_file(self, file_name: str) -> Path | None:
        path = Path(self.import_dir()) / Path(file_name).name
        return path if path.is_file() else None

    # ---------- отчёты ----------
    def diagnostics(self) -> dict[str, Any]:
        from parking.diagnostics import run_diagnostics

        return run_diagnostics(self.store.db_path)

    def _trigger_sales_recalc_async(
        self, cache_key: str, months: int, max_deals: int, max_won_deals: int
    ) -> None:
        with self._sales_recalc_lock:
            if cache_key in self._sales_recalc_active:
                return
            self._sales_recalc_active.add(cache_key)

        def _worker() -> None:
            try:
                from parking import sales

                res = sales.collect(months=months, max_deals=max_deals, max_won_deals=max_won_deals)
                if res.get("ok"):
                    res["cached_at"] = time.time()
                    self.store.set_setting(cache_key, json.dumps(res, ensure_ascii=False))
                    self.store.log(
                        "info",
                        "sales",
                        f"статистика продаж обновлена: услуг {res['totals']['services']}, "
                        f"продаж {res['totals']['count']}, "
                        f"выручка {res['totals']['amount']:.0f} ₽",
                    )
            except Exception as exc:
                self.store.log("error", "sales", f"ошибка пересчёта продаж: {exc}")
            finally:
                with self._sales_recalc_lock:
                    self._sales_recalc_active.discard(cache_key)

        t = threading.Thread(target=_worker, daemon=True, name=f"sales-recalc-{cache_key}")
        t.start()

    def sales_stats(
        self, months: int = 0, refresh: bool = False, max_deals: int = 1500, max_won_deals: int = 0
    ) -> dict[str, Any]:
        """Статистика продаж по услугам. Кэш на 30 минут (если не refresh)."""
        from parking import sales

        cache_key = (
            f"sales_cache_{months}_{max_deals}"
            if max_won_deals <= 0
            else f"sales_cache_{months}_{max_deals}_{max_won_deals}"
        )
        cached = self.store.get_setting(cache_key, "")
        if cached:
            try:
                obj: dict[str, Any] = json.loads(cached)
                is_fresh = (time.time() - float(obj.get("cached_at", 0))) < SALES_CACHE_SEC
                if is_fresh and not refresh:
                    obj["from_cache"] = True
                    return obj

                # Если кэш устарел или запрошен refresh — фоновый пересчёт, отдаём кэш сразу без таймаута
                self._trigger_sales_recalc_async(cache_key, months, max_deals, max_won_deals)
                obj["from_cache"] = True
                return obj
            except (ValueError, TypeError):
                pass

        # Нет кэша: синхронный расчёт
        res = sales.collect(months=months, max_deals=max_deals, max_won_deals=max_won_deals)
        if res.get("ok"):
            res["cached_at"] = time.time()
            self.store.set_setting(cache_key, json.dumps(res, ensure_ascii=False))
            self.store.log(
                "info",
                "sales",
                f"статистика продаж: услуг {res['totals']['services']}, "
                f"продаж {res['totals']['count']}, "
                f"выручка {res['totals']['amount']:.0f} ₽",
            )
        res["from_cache"] = False
        return res
