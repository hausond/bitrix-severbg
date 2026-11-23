"""pc_admin.py — интеграция панели с сервисом администрирования ПК pc-admin через REST API.

Панель — единственная точка входа пользователей: она проверяет вход и роль (pc_admin или admin) и шлёт
в pc-admin запросы с Bearer (PANEL_PC_ADMIN_TOKEN), `X-Actor` (имя вошедшего администратора — оно попадает
в аудит pc-admin) и `Idempotency-Key` у изменяющих запросов. Контракт — api/pc-admin.v1.yaml.
Ключа SSH и паролей машин панель не видит.
"""

from __future__ import annotations

import logging
import re
import uuid
from collections.abc import Iterator
from typing import Any

import httpx

_ACTOR_UNSAFE = re.compile(r"[^A-Za-z0-9_.@-]")

# httpx на уровне INFO пишет в журнал полный адрес запроса вместе со строкой запроса. В строке поиска устройств
# бывают MAC, IP и имена хостов (ПДн), в журнал они попадать не должны.
logging.getLogger("httpx").setLevel(logging.WARNING)
logging.getLogger("httpcore").setLevel(logging.WARNING)


class PcAdminError(Exception):
    """pc-admin недоступен или ответил ошибкой. Текст — без секретов."""

    def __init__(self, status: int, code: str, title: str, detail: str = "", retry_after: str = "") -> None:
        super().__init__(title)
        self.status = status
        self.code = code
        self.title = title
        self.detail = detail or title
        # Retry-After из ответа pc-admin (секунды) — для 429: через сколько можно повторить.
        self.retry_after = retry_after


def actor_name(login: str) -> str:
    """Имя администратора для X-Actor: допустимы латиница, цифры, «_», «.», «@», «-», до 100 символов."""
    return _ACTOR_UNSAFE.sub("_", login or "")[:100] or "unknown"


def _request_id(raw: str | None) -> str:
    try:
        return str(uuid.UUID(raw or ""))
    except ValueError:
        return str(uuid.uuid4())


class PcAdminStream:
    """Открытый потоковый ответ pc-admin (выгрузка CSV). Тело отдаётся кусками и не накапливается в памяти; закрывается
    после последнего куска или при обрыве (в том числе если клиент ушёл)."""

    def __init__(self, resp: httpx.Response, owned: httpx.Client | None) -> None:
        self._resp = resp
        self._owned = owned
        self.headers = resp.headers

    def iter_bytes(self) -> Iterator[bytes]:
        try:
            yield from self._resp.iter_bytes()
        except httpx.HTTPError:
            # Обрыв потока: статус уже отправлен, клиент увидит оборванный файл. Подробности в журнал не пишем.
            return
        finally:
            self.close()

    def close(self) -> None:
        self._resp.close()
        if self._owned is not None:
            self._owned.close()


class PcAdminAdapter:
    """Клиент pc-admin. Токен пуст — адаптер «не настроен»: любой вызов — 503."""

    def __init__(
        self,
        base_url: str,
        token: str,
        timeout: float = 60.0,
        client: httpx.Client | None = None,
    ) -> None:
        self.base_url = base_url.rstrip("/")
        self.token = token
        self.timeout = timeout
        self._client = client

    @property
    def configured(self) -> bool:
        return bool(self.token)

    def request(
        self,
        method: str,
        path: str,
        *,
        actor: str = "",
        params: dict[str, Any] | None = None,
        json: Any = None,
        content: bytes | None = None,
        content_type: str | None = None,
        idempotency_action: str = "",
        request_id: str | None = None,
        timeout: float | None = None,
        text: bool = False,
    ) -> Any:
        """Выполняет запрос. Ответ — разобранный JSON (None для 204). Ошибка — PcAdminError.

        timeout — свой срок запроса (медленные опросы брандмауэра и команды записи над службами); пусто — общий.
        text — ответ отдаётся строкой, без разбора JSON (скачивание текста конфигурации).
        """
        if not self.configured:
            raise PcAdminError(
                503,
                "pc_admin_not_configured",
                "Сервис pc-admin не подключён",
                "не задан PANEL_PC_ADMIN_TOKEN",
            )
        headers = {"Authorization": f"Bearer {self.token}", "X-Request-ID": _request_id(request_id)}
        if actor:
            headers["X-Actor"] = actor_name(actor)
        if idempotency_action:
            # Каждое нажатие кнопки — отдельная операция: ключ уникален (повтор запроса из UI не склеивается).
            headers["Idempotency-Key"] = f"panel:pcadmin:{idempotency_action}:{uuid.uuid4().hex}"
        if content_type:
            headers["Content-Type"] = content_type
        try:
            resp = self._send(method, path, headers, params, json, content, timeout)
        except httpx.HTTPError:
            raise PcAdminError(502, "upstream_unavailable", "Сервис pc-admin недоступен") from None
        return self._parse(resp, text)

    def open_stream(
        self,
        method: str,
        path: str,
        *,
        actor: str = "",
        params: dict[str, Any] | None = None,
        request_id: str | None = None,
        timeout: float | None = None,
    ) -> PcAdminStream:
        """Открывает потоковый ответ без чтения тела. Ошибка pc-admin (статус 4xx/5xx) — PcAdminError, как у request."""
        if not self.configured:
            raise PcAdminError(
                503,
                "pc_admin_not_configured",
                "Сервис pc-admin не подключён",
                "не задан PANEL_PC_ADMIN_TOKEN",
            )
        headers = {"Authorization": f"Bearer {self.token}", "X-Request-ID": _request_id(request_id)}
        if actor:
            headers["X-Actor"] = actor_name(actor)
        owned = None if self._client is not None else httpx.Client(base_url=self.base_url, timeout=self.timeout)
        client: httpx.Client = self._client or owned  # type: ignore[assignment]
        try:
            req = client.build_request(method, path, headers=headers, params=params)
            if timeout is not None:
                req.extensions["timeout"] = httpx.Timeout(timeout).as_dict()
            resp = client.send(req, stream=True)
        except httpx.HTTPError:
            if owned is not None:
                owned.close()
            raise PcAdminError(502, "upstream_unavailable", "Сервис pc-admin недоступен") from None
        if resp.status_code >= 400:
            try:
                resp.read()
                self._parse(resp)
            finally:
                resp.close()
                if owned is not None:
                    owned.close()
        return PcAdminStream(resp, owned)

    def _send(
        self,
        method: str,
        path: str,
        headers: dict[str, str],
        params: dict[str, Any] | None,
        json: Any,
        content: bytes | None,
        timeout: float | None = None,
    ) -> httpx.Response:
        kwargs: dict[str, Any] = {"headers": headers, "params": params, "json": json, "content": content}
        if json is None:
            kwargs.pop("json")
        if content is None:
            kwargs.pop("content")
        if timeout is not None:
            kwargs["timeout"] = timeout
        if self._client is not None:
            return self._client.request(method, path, **kwargs)
        with httpx.Client(base_url=self.base_url, timeout=self.timeout) as client:
            return client.request(method, path, **kwargs)

    @staticmethod
    def _parse(resp: httpx.Response, text: bool = False) -> Any:
        if resp.status_code < 400:
            if text:
                return resp.text
            return resp.json() if resp.content else None
        try:
            body = resp.json()
        except ValueError:
            body = {}
        if not isinstance(body, dict):
            body = {}
        code = str(body.get("code") or "upstream_unavailable")
        title = str(body.get("title") or "Ошибка pc-admin")
        detail = str(body.get("detail") or title)
        status = resp.status_code
        if status == 401:
            # Токен панели не принят сервисом: для пользователя это не «нужно войти», а сбой связки.
            raise PcAdminError(502, "pc_admin_auth_failed", "Сервис pc-admin не принял токен панели")
        retry_after = resp.headers.get("Retry-After", "").strip()
        if not retry_after.isdigit():
            retry_after = ""
        raise PcAdminError(status, code, title, detail, retry_after)
