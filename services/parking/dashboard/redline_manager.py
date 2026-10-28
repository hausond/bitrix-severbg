#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
redline_manager.py — Централизованный менеджер сессий и сериализации запросов к камерам Redline.

Решает проблемы:
  1. Аппаратная блокировка IP камеры на 180 секунд после 3 неверных/параллельных входов:
     - Обеспечивает строгую сериализацию вызовов к каждой камере (Per-camera Mutex: threading.Lock).
     - Предотвращает гонки потоков при одновременных запросах из UI, автодобавления и мониторинга.
     - Отслеживает неудачные попытки и активирует защитный кулдаун (30 с) уже при 2 неудачах,
       не допуская 3-й попытки, вызывающей аппаратный бан камеры.
  2. Изоляция сессий в оперативной памяти (In-Memory Session Store):
     - Токены X-csrftoken и сессионные cookies хранятся в оперативной памяти процесса.
     - Полностью исключена запись и коллизии в общем файле .session_cookie на диске.
     - Сессии изолированы индивидуально по каждой камере (по host/ip).
"""

from __future__ import annotations

import os
import sys
import threading
import time
from typing import Any, Callable, TypeVar

HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPTS_DIR = os.path.abspath(os.path.join(HERE, "..", "scripts"))
if SCRIPTS_DIR not in sys.path:
    sys.path.insert(0, SCRIPTS_DIR)

from redline_api import RedlineClient  # noqa: E402

T = TypeVar("T")


class RedlineSessionManager:
    """Менеджер сессий и потокобезопасный доступ к камерам Redline."""

    _instance: RedlineSessionManager | None = None
    _singleton_lock = threading.RLock()

    def __init__(self) -> None:
        self._sessions: dict[str, dict[str, Any]] = {}
        self._locks: dict[str, threading.RLock] = {}
        self._failed_counts: dict[str, int] = {}
        self._cooldowns: dict[str, float] = {}
        self._global_lock = threading.RLock()

    @classmethod
    def get_instance(cls) -> RedlineSessionManager:
        with cls._singleton_lock:
            if cls._instance is None:
                cls._instance = cls()
            return cls._instance

    @classmethod
    def reset_instance(cls) -> None:
        """Сброс экземпляра (используется для изоляции тестов)."""
        with cls._singleton_lock:
            cls._instance = None

    def lock_for(self, host: str) -> threading.Lock:
        """Возвращает персональный мьютекс для конкретного хоста камеры.

        Запросы к РАЗНЫМ камерам могут выполняться параллельно,
        запросы к ОДНОЙ камере строго сериализуются.
        """
        with self._global_lock:
            if host not in self._locks:
                self._locks[host] = threading.RLock()
            return self._locks[host]

    def get_session_data(self, host: str) -> dict[str, Any]:
        """Возвращает in-memory словарь сессии для конкретного хоста."""
        with self._global_lock:
            if host not in self._sessions:
                self._sessions[host] = {
                    "token": None,
                    "cookie": None,
                    "authenticated_at": 0.0,
                }
            return self._sessions[host]

    def clear_session(self, host: str) -> None:
        """Сбрасывает сохраненную сессию для камеры (например, при 401)."""
        with self._global_lock:
            if host in self._sessions:
                self._sessions[host]["token"] = None
                self._sessions[host]["cookie"] = None
                self._sessions[host]["authenticated_at"] = 0.0

    def is_in_cooldown(self, host: str) -> tuple[bool, float]:
        """Проверяет, находится ли камера в защитном кулдауне против бана IP."""
        with self._global_lock:
            until = self._cooldowns.get(host, 0.0)
            now = time.time()
            if now < until:
                return True, round(until - now, 1)
            return False, 0.0

    def record_auth_success(self, host: str, token: str | None, cookie: str | None) -> None:
        """Фиксирует успешный вход или подтверждение сессии, сбрасывает счетчик неудач."""
        with self._global_lock:
            self._failed_counts[host] = 0
            self._cooldowns.pop(host, None)
            sess = self.get_session_data(host)
            sess["token"] = token
            sess["cookie"] = cookie
            sess["authenticated_at"] = time.time()

    def record_auth_failure(self, host: str, reason: str = "") -> None:
        """Фиксирует ошибку авторизации (401 / неверный пароль / таймаут сокета).

        Если зафиксировано 2 неудачи подряд — включаем превентивный кулдаун 30 секунд,
        чтобы не допустить 3-й попытки, приводящей к аппаратной блокировке на 180 секунд.
        """
        with self._global_lock:
            failures = self._failed_counts.get(host, 0) + 1
            self._failed_counts[host] = failures
            if failures >= 2:
                # Превентивный кулдаун 30 секунд
                self._cooldowns[host] = time.time() + 30.0

    def get_client(self, cam: dict, timeout: float = 10.0) -> RedlineClient:
        """Создает экземпляр RedlineClient, привязанный к in-memory сессии камеры."""
        host = cam["host"]
        port = cam.get("port", 80)
        https = bool(cam.get("https", False))
        session_dict = self.get_session_data(host)
        return RedlineClient(
            host=host,
            port=port,
            https=https,
            timeout=timeout,
            userhash_mode="off",
            session_path=None,             # файл на диске НЕ используется!
            in_memory_session=session_dict,
        )

    def execute_camera_op(
        self,
        cam: dict,
        user: str,
        password: str,
        func: Callable[[RedlineClient], T],
        timeout: float = 10.0,
    ) -> T:
        """Выполняет операцию с камерой под защитой персонального мьютекса и проверки кулдауна.

        Гарантии:
          - Строго один активный запрос к камере в один момент времени.
          - Проверка защитного кулдауна перед входом.
          - Переиспользование in-memory сессии (без лишних повторных входов).
          - Обновление сессии в памяти при успехе.
          - Учет ошибок авторизации и защита от аппаратного бана на 180 с.
        """
        host = cam["host"]

        # 1. Быстрая проверка кулдауна до захвата блокировки
        in_cool, rem = self.is_in_cooldown(host)
        if in_cool:
            raise RuntimeError(
                f"Камера {host} во временном защитном кулдауне ({rem} с) во избежание блокировки IP"
            )

        # 2. Сериализация вызова через персональный мьютекс камеры
        lock = self.lock_for(host)
        with lock:
            # Повторная проверка кулдауна после захвата мьютекса
            in_cool, rem = self.is_in_cooldown(host)
            if in_cool:
                raise RuntimeError(
                    f"Камера {host} во временном защитном кулдауне ({rem} с) во избежание блокировки IP"
                )

            cli = self.get_client(cam, timeout=timeout)

            # Проверяем или восстанавливаем сессию
            if user:
                if not cli.ensure_auth(user, password):
                    self.record_auth_failure(host, "ensure_auth failed")
                    raise RuntimeError(f"Не удалось авторизоваться на камере {host}")

            try:
                res = func(cli)
                self.record_auth_success(host, cli.token, cli.session_cookie)
                return res
            except Exception as exc:
                err_str = str(exc).lower()
                if "401" in err_str or "unauthorized" in err_str:
                    self.record_auth_failure(host, str(exc))
                raise

    def stats(self) -> dict[str, dict[str, Any]]:
        """Возвращает статус сессий и кулдаунов по всем камерам."""
        with self._global_lock:
            result = {}
            for host, sess in self._sessions.items():
                in_cool, rem = self.is_in_cooldown(host)
                result[host] = {
                    "has_token": bool(sess.get("token")),
                    "has_cookie": bool(sess.get("cookie")),
                    "authenticated_at": sess.get("authenticated_at", 0.0),
                    "failed_attempts": self._failed_counts.get(host, 0),
                    "in_cooldown": in_cool,
                    "cooldown_remaining_sec": rem,
                }
            return result


def get_redline_manager() -> RedlineSessionManager:
    """Глобальный доступ к менеджеру сессий Redline."""
    return RedlineSessionManager.get_instance()
