#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
services.py — Управление фоновыми службами и планировщиком (BackgroundServices).

Отделяет управление потоками, периодическими таймерами и планировщиком от
HTTP-сервера и роутера API (app.py).

Компоненты:
  * BackgroundMonitor: периодический опрос камер, тихое автообновление заявок Битрикса,
    фоновый сбор логов домофонов (Beward).
  * BackgroundServices: координатор жизненного цикла всех фоновых служб приложения
    (монитор + планировщик бэкапов Scheduler).
"""

from __future__ import annotations

import logging
import threading
import time
from typing import Any, Callable


class BackgroundMonitor:
    """Фоновый мониторинг оборудования и очередей:
    - Периодический опрос доступности камер Redline.
    - Тихое автообновление заявок Битрикс24 (без мутаций в CRM).
    - Автоматический сбор журналов домофонных панелей Beward.
    """

    def __init__(
        self,
        check_cameras_fn: Callable[[], Any],
        refresh_deals_fn: Callable[[], int],
        collect_intercom_logs_fn: Callable[[], Any] | None = None,
        is_sync_running_fn: Callable[[], bool] | None = None,
        get_setting_fn: Callable[[str, str], str] | None = None,
        log_fn: Callable[[str, str, str], None] | None = None,
        interval: int = 60,
        ic_refresh_fn: Callable[[], int] | None = None,
        ic_is_running_fn: Callable[[], bool] | None = None,
    ) -> None:
        self.check_cameras_fn = check_cameras_fn
        self.refresh_deals_fn = refresh_deals_fn
        self.collect_intercom_logs_fn = collect_intercom_logs_fn
        self.is_sync_running_fn = is_sync_running_fn or (lambda: False)
        self.get_setting_fn = get_setting_fn or (lambda k, d: d)
        self.log_fn = log_fn or (lambda lvl, src, msg: None)
        self.interval = interval
        # Домофония: тихое обновление заявок лиц (чтение Битрикса).
        self.ic_refresh_fn = ic_refresh_fn
        self.ic_is_running_fn = ic_is_running_fn or (lambda: False)

        self.stop_event = threading.Event()
        self.thread: threading.Thread | None = None
        self.last_deals_refresh = 0.0
        self.last_ic_collect = 0.0
        self.last_ic_refresh = 0.0

    def _loop(self) -> None:
        while not self.stop_event.is_set():
            refresh_sec = int(self.get_setting_fn("deals_refresh_sec", "300"))
            ic_sec = int(self.get_setting_fn("intercom_logs_sec", "300"))

            # 1. Проверка доступности камер
            try:
                self.check_cameras_fn()
            except Exception as exc:  # noqa: BLE001
                self.log_fn("error", "monitor", f"ошибка проверки камер: {exc}")

            # 2. Тихое автообновление заявок Битрикс24
            try:
                now = time.time()
                if (
                    refresh_sec > 0
                    and not self.is_sync_running_fn()
                    and (now - self.last_deals_refresh >= refresh_sec)
                ):
                    self.refresh_deals_fn()
                    self.last_deals_refresh = now
            except Exception as exc:  # noqa: BLE001
                self.log_fn("error", "monitor", f"ошибка обновления заявок: {exc}")

            # 3. Автосбор логов домофонов (Beward)
            if self.collect_intercom_logs_fn:
                try:
                    now = time.time()
                    if ic_sec > 0 and (now - self.last_ic_collect >= ic_sec):
                        self.collect_intercom_logs_fn()
                        self.last_ic_collect = now
                except Exception as exc:  # noqa: BLE001
                    self.log_fn("error", "monitor", f"ошибка автосбора логов домофонов: {exc}")

            # 4. Тихое обновление заявок домофонии (если не работает автодобавление лиц)
            if self.ic_refresh_fn:
                try:
                    now = time.time()
                    if (refresh_sec > 0 and not self.ic_is_running_fn()
                            and (now - self.last_ic_refresh >= refresh_sec)):
                        self.ic_refresh_fn()
                        self.last_ic_refresh = now
                except Exception as exc:  # noqa: BLE001
                    self.log_fn("error", "monitor",
                                f"ошибка обновления заявок домофонии: {exc}")

            self.stop_event.wait(self.interval)

    def start(self) -> None:
        if self.thread and self.thread.is_alive():
            return
        self.stop_event.clear()
        self.thread = threading.Thread(target=self._loop, name="BackgroundMonitor", daemon=True)
        self.thread.start()

    def stop(self, timeout: float = 2.0) -> None:
        self.stop_event.set()
        if self.thread and self.thread.is_alive():
            self.thread.join(timeout=timeout)

    def is_alive(self) -> bool:
        return bool(self.thread and self.thread.is_alive())


class BackgroundServices:
    """Единый менеджер жизненного цикла фоновых служб приложения:
    - Мониторинг камер и очередей (BackgroundMonitor).
    - Расписание резервного копирования (Scheduler).
    """

    def __init__(self, monitor: BackgroundMonitor, scheduler: Any = None) -> None:
        self.monitor = monitor
        self.scheduler = scheduler

    def start_all(self) -> None:
        """Запускает все фоновые процессы."""
        if self.monitor:
            self.monitor.start()
        if self.scheduler:
            self.scheduler.start()

    def stop_all(self, timeout: float = 2.0) -> None:
        """Корректно останавливает все фоновые процессы."""
        if self.monitor and hasattr(self.monitor, "stop"):
            try:
                self.monitor.stop(timeout=timeout)
            except TypeError:
                self.monitor.stop()
        if self.scheduler and hasattr(self.scheduler, "stop"):
            try:
                self.scheduler.stop(timeout=timeout)
            except TypeError:
                self.scheduler.stop()

    def status(self) -> dict:
        """Возвращает текущее состояние служб."""
        return {
            "monitor_alive": self.monitor.is_alive() if self.monitor else False,
            "scheduler_alive": bool(
                self.scheduler
                and hasattr(self.scheduler, "thread")
                and self.scheduler.thread
                and self.scheduler.thread.is_alive()
            ),
        }
