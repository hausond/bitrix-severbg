"""
monitor.py — фоновые службы сервиса parking и их координатор.

Отделяет потоки и периодические таймеры от HTTP API (api/routes.py).

Компоненты:
  * BackgroundMonitor: периодический опрос камер и тихое автообновление заявок Битрикса
    (сбор логов домофонов — у панели, services/panel).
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
    """

    def __init__(
        self,
        check_cameras_fn: Callable[[], Any],
        refresh_deals_fn: Callable[[], int],
        is_sync_running_fn: Callable[[], bool] | None = None,
        get_setting_fn: Callable[[str, str], str] | None = None,
        log_fn: Callable[[str, str, str], None] | None = None,
        interval: int = 60,
    ) -> None:
        self.check_cameras_fn = check_cameras_fn
        self.refresh_deals_fn = refresh_deals_fn
        self.is_sync_running_fn = is_sync_running_fn or (lambda: False)
        self.get_setting_fn = get_setting_fn or (lambda k, d: d)
        self.log_fn = log_fn or (lambda lvl, src, msg: None)
        self.interval = interval

        self.stop_event = threading.Event()
        self.thread: threading.Thread | None = None
        self.last_deals_refresh = 0.0

    def _loop(self) -> None:
        while not self.stop_event.is_set():
            refresh_sec = int(self.get_setting_fn("deals_refresh_sec", "300"))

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
