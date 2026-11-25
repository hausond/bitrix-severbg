"""bot.py — интеграция панели с сервисом бота max-gateway через REST API.

Панель — единственная точка входа пользователей: она проверяет вход и роль и шлёт в max-gateway запросы
с Bearer (PANEL_BOT_TOKEN), `X-Request-ID` и `Idempotency-Key` у изменяющих действий. Контракт —
api/max-gateway.v1.yaml: состояние домофонов, журнал и настройки оповещений в MAX, ручной цикл проверки.
Токена MAX панель не видит.
"""

from __future__ import annotations

import logging
import uuid
from typing import Any

import httpx

# httpx на уровне INFO пишет в журнал полный адрес запроса вместе со строкой запроса.
logging.getLogger("httpx").setLevel(logging.WARNING)
logging.getLogger("httpcore").setLevel(logging.WARNING)


class BotError(Exception):
    """Сервис бота недоступен или ответил ошибкой. Текст — без секретов."""

    def __init__(self, status: int, code: str, title: str, detail: str = "", retry_after: str = "") -> None:
        super().__init__(title)
        self.status = status
        self.code = code
        self.title = title
        self.detail = detail or title
        # Retry-After из ответа max-gateway (секунды) — для 429: через сколько можно повторить.
        self.retry_after = retry_after


def _request_id(raw: str | None) -> str:
    try:
        return str(uuid.UUID(raw or ""))
    except ValueError:
        return str(uuid.uuid4())


class BotAdapter:
    """Клиент max-gateway. Токен пуст — адаптер «не настроен»: любой вызов — 503."""

    def __init__(
        self,
        base_url: str,
        token: str,
        timeout: float = 30.0,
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
        params: dict[str, Any] | None = None,
        json: Any = None,
        request_id: str | None = None,
        idempotency_action: str = "",
        timeout: float | None = None,
    ) -> Any:
        """Выполняет запрос. Ответ — разобранный JSON (None для 204). Ошибка — BotError."""
        if not self.configured:
            raise BotError(
                503,
                "bot_not_configured",
                "Сервис бота не подключён",
                "не задан PANEL_BOT_TOKEN",
            )
        headers = {"Authorization": f"Bearer {self.token}", "X-Request-ID": _request_id(request_id)}
        if idempotency_action:
            # Каждое нажатие кнопки — отдельная операция: ключ уникален (повтор запроса из UI не склеивается).
            headers["Idempotency-Key"] = f"panel:bot:{idempotency_action}:{uuid.uuid4().hex}"
        try:
            resp = self._send(method, path, headers, params, json, timeout)
        except httpx.HTTPError:
            raise BotError(502, "upstream_unavailable", "Сервис бота недоступен") from None
        return self._parse(resp)

    def _send(
        self,
        method: str,
        path: str,
        headers: dict[str, str],
        params: dict[str, Any] | None,
        json: Any,
        timeout: float | None = None,
    ) -> httpx.Response:
        kwargs: dict[str, Any] = {"headers": headers, "params": params, "json": json}
        if json is None:
            kwargs.pop("json")
        if timeout is not None:
            kwargs["timeout"] = timeout
        if self._client is not None:
            return self._client.request(method, path, **kwargs)
        with httpx.Client(base_url=self.base_url, timeout=self.timeout) as client:
            return client.request(method, path, **kwargs)

    @staticmethod
    def _parse(resp: httpx.Response) -> Any:
        if resp.status_code < 400:
            return resp.json() if resp.content else None
        try:
            body = resp.json()
        except ValueError:
            body = {}
        if not isinstance(body, dict):
            body = {}
        code = str(body.get("code") or "upstream_unavailable")
        title = str(body.get("title") or "Ошибка сервиса бота")
        detail = str(body.get("detail") or title)
        status = resp.status_code
        if status == 401:
            # Токен панели не принят сервисом: для пользователя это не «нужно войти», а сбой связки.
            raise BotError(502, "bot_auth_failed", "Сервис бота не принял токен панели")
        retry_after = resp.headers.get("Retry-After", "").strip()
        if not retry_after.isdigit():
            retry_after = ""
        raise BotError(status, code, title, detail, retry_after)
