"""
auth.py — Модуль аутентификации, авторизации и сессий панели управления.
Соответствует docs/engineering-standards.md:
- Разграничение ролей (admin, operator, pc_admin).
- Сессионные токены (HttpOnly, SameSite=Lax).
- Межсервисная авторизация по Bearer-токену (раздел 6.7).
- Сверка паролей и токенов за константное время (hmac.compare_digest).
- Использование стандартной библиотеки Python (hashlib, hmac, secrets).
"""

from __future__ import annotations

import hashlib
import hmac
import os
import secrets
import time
from dataclasses import dataclass
from http.cookies import SimpleCookie
from typing import TYPE_CHECKING, Any

if TYPE_CHECKING:
    from panel.store import Store

DEFAULT_SESSION_TTL = 8 * 3600  # 8 часов


@dataclass
class UserSession:
    session_id: str
    user_login: str
    role: str  # "admin" | "operator" | "pc_admin"
    expires_at: int
    ip_address: str = ""


# Число итераций для НОВЫХ хэшей (OWASP, PBKDF2-HMAC-SHA256). Старые хэши хранят своё число
# в формате pbkdf2_sha256$<итерации>$<соль>$<ключ> и проверяются с ним.
PBKDF2_ITERATIONS = 600_000


def hash_password(password: str) -> str:
    """Генерирует криптографический хэш пароля PBKDF2-HMAC-SHA256 (PBKDF2_ITERATIONS итераций)."""
    salt = secrets.token_bytes(16)
    dk = hashlib.pbkdf2_hmac("sha256", password.encode("utf-8"), salt, PBKDF2_ITERATIONS)
    return f"pbkdf2_sha256${PBKDF2_ITERATIONS}${salt.hex()}${dk.hex()}"


def verify_password(password: str, stored_hash_or_plain: str) -> bool:
    """Проверяет пароль за константное время. Поддерживает PBKDF2-хэш или строку из env."""
    if not stored_hash_or_plain:
        return False
    parts = stored_hash_or_plain.split("$")
    if len(parts) == 4 and parts[0] == "pbkdf2_sha256":
        try:
            salt = bytes.fromhex(parts[2])
            iterations = int(parts[1])
            expected_dk = bytes.fromhex(parts[3])
            actual_dk = hashlib.pbkdf2_hmac("sha256", password.encode("utf-8"), salt, iterations)
            return hmac.compare_digest(expected_dk, actual_dk)
        except Exception:
            return False
    # Если в .env задан обычный текст пароля
    return hmac.compare_digest(password.encode("utf-8"), stored_hash_or_plain.encode("utf-8"))


class AuthManager:
    """Менеджер аутентификации пользователей и валидации сессий."""

    def __init__(self, store: Store) -> None:
        self.store = store
        self.admin_login = (os.environ.get("PANEL_ADMIN_LOGIN") or "admin").strip()
        self.admin_pwd = (os.environ.get("PANEL_ADMIN_PASSWORD") or "admin").strip()

        self.operator_login = (os.environ.get("PANEL_OPERATOR_LOGIN") or "operator").strip()
        self.operator_pwd = (os.environ.get("PANEL_OPERATOR_PASSWORD") or "example_operator").strip()

        # Администратор ПК (роль pc_admin, раздел «Администрирование ПК»). Пароля по умолчанию нет:
        # без PANEL_PC_ADMIN_PASSWORD такой учётной записи не существует.
        self.pc_admin_login = (os.environ.get("PANEL_PC_ADMIN_LOGIN") or "pcadmin").strip()
        self.pc_admin_pwd = (os.environ.get("PANEL_PC_ADMIN_PASSWORD") or "").strip()

        # Межсервисный Bearer-токен для вызовов внутри Docker-сети
        self.bearer_token = (os.environ.get("PANEL_BEARER_TOKEN") or
                             os.environ.get("SERVICE_AUTH_TOKEN") or "").strip()

        if self.admin_pwd == "admin" or self.operator_pwd in ("operator", "example_operator"):
            self.store.log(
                "warn", "auth",
                "Используются стандартные пароли панели (admin/operator). Задайте пароли в .env!"
            )

    def authenticate_credentials(self, login: str, password: str) -> tuple[str, str] | None:
        """Проверяет логин/пароль. Возвращает (user_login, role) или None."""
        if not login or not password:
            return None
        login = login.strip()

        # Проверка администратора
        if hmac.compare_digest(login.encode("utf-8"), self.admin_login.encode("utf-8")):
            if verify_password(password, self.admin_pwd):
                return self.admin_login, "admin"

        # Проверка оператора
        if hmac.compare_digest(login.encode("utf-8"), self.operator_login.encode("utf-8")):
            if verify_password(password, self.operator_pwd):
                return self.operator_login, "operator"

        # Проверка администратора ПК (только если пароль задан)
        if self.pc_admin_pwd and hmac.compare_digest(login.encode("utf-8"), self.pc_admin_login.encode("utf-8")):
            if verify_password(password, self.pc_admin_pwd):
                return self.pc_admin_login, "pc_admin"

        return None

    def authenticate_bearer(self, auth_header: str) -> UserSession | None:
        """Проверяет Bearer-токен межсервисного взаимодействия за константное время."""
        if not self.bearer_token or not auth_header:
            return None
        parts = auth_header.strip().split(" ", 1)
        if len(parts) == 2 and parts[0].lower() == "bearer":
            token = parts[1].strip()
            if hmac.compare_digest(token.encode("utf-8"), self.bearer_token.encode("utf-8")):
                now = int(time.time())
                return UserSession(
                    session_id="bearer_service",
                    user_login="gateway_service",
                    role="admin",
                    expires_at=now + 3600,
                    ip_address="internal_network"
                )
        return None

    def create_session(self, user_login: str, role: str, ip_address: str = "",
                       ttl_seconds: int = DEFAULT_SESSION_TTL) -> UserSession:
        """Создает и сохраняет новую пользовательскую сессию."""
        session_id = secrets.token_hex(32)
        expires_at = int(time.time()) + ttl_seconds
        self.store.save_session(session_id, user_login, role, expires_at, ip_address)
        return UserSession(
            session_id=session_id,
            user_login=user_login,
            role=role,
            expires_at=expires_at,
            ip_address=ip_address
        )

    def get_session_from_headers(self, headers: Any, client_ip: str = "") -> UserSession | None:
        """Извлекает и проверяет сессию из Authorization Bearer или Cookie."""
        # 1. Сначала проверяем Bearer-токен (межсервисные вызовы)
        auth_header = headers.get("Authorization") or ""
        if auth_header:
            if session := self.authenticate_bearer(auth_header):
                return session

        # 2. Проверяем Cookie: session_id=... или panel_session=...
        cookie_header = headers.get("Cookie") or ""
        if cookie_header:
            cookies: SimpleCookie[str] = SimpleCookie()
            try:
                cookies.load(cookie_header)
                sid = ""
                if "session_id" in cookies:
                    sid = cookies["session_id"].value
                elif "panel_session" in cookies:
                    sid = cookies["panel_session"].value

                if sid and (row := self.store.get_session(sid)):
                    return UserSession(
                        session_id=row["session_id"],
                        user_login=row["user_login"],
                        role=row["role"],
                        expires_at=row["expires_at"],
                        ip_address=row.get("ip_address") or client_ip
                    )
            except Exception:
                pass

        return None

    def destroy_session(self, session_id: str) -> None:
        """Удаляет сессию при выходе из системы."""
        self.store.delete_session(session_id)

    @staticmethod
    def has_permission(user_role: str, required_role: str) -> bool:
        """Проверяет достаточность прав роли.

        admin имеет доступ ко всему, operator — только к operator, pc_admin (раздел
        «Администрирование ПК») — только к pc_admin.
        """
        if user_role == "admin":
            return True
        return user_role in ("operator", "pc_admin") and user_role == required_role

    @staticmethod
    def cookie_set_header(
        session_id: str, max_age: int = DEFAULT_SESSION_TTL, secure: bool = False
    ) -> str:
        """Формирует безопасный заголовок установки Cookie."""
        sec = "; Secure" if secure else ""
        return f"session_id={session_id}; Path=/; HttpOnly; SameSite=Lax; Max-Age={max_age}{sec}"

    @staticmethod
    def cookie_clear_header(secure: bool = False) -> str:
        """Формирует заголовок очистки Cookie."""
        sec = "; Secure" if secure else ""
        return f"session_id=; Path=/; HttpOnly; SameSite=Lax; Max-Age=0; Expires=Thu, 01 Jan 1970 00:00:00 GMT{sec}"
