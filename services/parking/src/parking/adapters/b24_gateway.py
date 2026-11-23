"""
b24_gateway.py — воронка 1 через bitrix-gateway (B24_TRANSPORT=gateway).

Тот же интерфейс, что у прямого B24Client (list_deal_items, get_deal, contact_info,
update_deal_stage), поверх сгенерированного клиента clients/python/bitrix_gateway.
Выбирает транспорт b24_client.make_client(); напрямую этот модуль не импортировать.

Защиты записи (режим, воронки, стадии, белый список сделок deal_ids) живут в политике
шлюза для вызывающего parking; B24_WRITE_WHITELIST здесь не применяется. Лимит запросов к
порталу держит шлюз.

Переменные окружения:
    PARKING_BITRIX_GW_URL      адрес шлюза (по умолчанию http://127.0.0.1:8083)
    PARKING_BITRIX_GW_TOKEN    токен парковок (у шлюза — BITRIX_GW_TOKEN_PARKING) — секрет
    PARKING_BITRIX_GW_TIMEOUT  таймаут запроса, с (по умолчанию 30)

Нужны пакеты httpx и attrs (зависимости сгенерированного клиента).
"""

from __future__ import annotations

import os
import sys
import threading
import uuid
from dataclasses import dataclass
from decimal import Decimal
from typing import Any

from parking.adapters.b24_client import PORTAL_PAGE, B24Error, B24Forbidden, _fix_case

ENV_URL = "PARKING_BITRIX_GW_URL"
ENV_TOKEN = "PARKING_BITRIX_GW_TOKEN"
ENV_TIMEOUT = "PARKING_BITRIX_GW_TIMEOUT"
DEFAULT_URL = "http://127.0.0.1:8083"
DEFAULT_TIMEOUT = 30.0

CALLER = "parking"


class GatewayConfigError(Exception):
    """Режим gateway настроен неверно. Текст называет параметр, но не значение секрета."""


@dataclass(frozen=True, slots=True)
class GatewayConfig:
    url: str
    token: str
    timeout: float

    @classmethod
    def from_env(cls) -> GatewayConfig:
        url = (os.environ.get(ENV_URL, "").strip() or DEFAULT_URL).rstrip("/")
        if not url.startswith(("http://", "https://")):
            raise GatewayConfigError(f"{ENV_URL}: ожидается адрес http:// или https://")
        token = os.environ.get(ENV_TOKEN, "").strip()
        if not token:
            raise GatewayConfigError(
                f"B24_TRANSPORT=gateway: не задан {ENV_TOKEN} (токен вызывающего parking; "
                f"у шлюза — BITRIX_GW_TOKEN_PARKING)")
        raw_timeout = os.environ.get(ENV_TIMEOUT, "").strip()
        try:
            timeout = float(raw_timeout) if raw_timeout else DEFAULT_TIMEOUT
        except ValueError:
            raise GatewayConfigError(f"{ENV_TIMEOUT}: ожидается число секунд") from None
        if timeout <= 0:
            raise GatewayConfigError(f"{ENV_TIMEOUT}: ожидается положительное число секунд")
        return cls(url=url, token=token, timeout=timeout)


def _load_generated() -> Any:
    """Пакет bitrix_gateway (clients/python/bitrix_gateway — зависимость пакета, pyproject.toml)."""
    try:
        import bitrix_gateway
    except ImportError as exc:
        raise GatewayConfigError(
            "B24_TRANSPORT=gateway: не загружается клиент clients/python/bitrix_gateway "
            f"({exc.name or exc})") from None
    return bitrix_gateway


def idempotency_key(deal_id: int, action: str, attempt: int) -> str:
    """Ключ идемпотентности по docs/architecture.md §4: parking:deal:<id>:<действие>:<попытка>."""
    return f"{CALLER}:deal:{int(deal_id)}:{action}:{int(attempt)}"


def _request_id() -> Any:
    """X-Request-ID текущего запроса панели или цикла (UUIDv7) для сквозной трассировки.

    Строка, а не uuid.UUID: сгенерированный клиент кладёт значение в заголовок как есть,
    а httpx принимает только str/bytes.
    """
    try:
        from parking.jsonlog import get_current_request_id
        return str(uuid.UUID(get_current_request_id()))
    except (ImportError, ValueError, TypeError):
        from bitrix_gateway.types import UNSET
        return UNSET


class B24GatewayClient:
    """Клиент воронки 1 через bitrix-gateway с интерфейсом прямого B24Client."""

    def __init__(self, cfg: GatewayConfig, http_client: Any = None) -> None:
        gen = _load_generated()
        import httpx

        self.cfg = cfg
        self.client = http_client or gen.AuthenticatedClient(
            base_url=cfg.url, token=cfg.token, timeout=httpx.Timeout(cfg.timeout))

    # ---------- чтение ----------
    def list_deal_items(self, category: int, stages: list[str] | None, limit: int) -> list[dict]:
        """Сделки воронки (сырые поля портала), новые сначала; одна страница, как у B24Client."""
        from bitrix_gateway.api.deals import list_deals
        from bitrix_gateway.models import DealList, ListDealsOrder
        from bitrix_gateway.types import UNSET

        page = min(limit, PORTAL_PAGE) if limit else PORTAL_PAGE
        resp = self._read(lambda: list_deals.sync_detailed(
            client=self.client, category_id=category, stage_id=list(stages) if stages else UNSET,
            order=ListDealsOrder.ID_DESC, limit=page, x_request_id=_request_id()))
        if not isinstance(resp.parsed, DealList):
            raise B24Error(_problem_text("listDeals", resp))
        return [_raw_item(d) for d in resp.parsed.items][:page]

    def get_deal(self, deal_id: int) -> dict:
        """Сделка в обёртке ответа портала: {"result": {"item": {...}}} или словарь ошибки."""
        from bitrix_gateway.api.deals import get_deal
        from bitrix_gateway.models import Deal

        try:
            resp = self._read(lambda: get_deal.sync_detailed(
                int(deal_id), client=self.client, x_request_id=_request_id()))
        except B24Error as exc:
            return {"_conn_error": str(exc)}
        if isinstance(resp.parsed, Deal):
            return {"result": {"item": _raw_item(resp.parsed)}}
        return _error_dict(resp)

    def contact_info(self, contact_id: int) -> dict:
        """ФИО и телефон контакта (как B24Client.contact_info). Ошибка — B24Error."""
        from bitrix_gateway.api.contacts import get_contact
        from bitrix_gateway.models import Contact
        from bitrix_gateway.types import Unset

        resp = self._read(lambda: get_contact.sync_detailed(
            int(contact_id), client=self.client, x_request_id=_request_id()))
        if not isinstance(resp.parsed, Contact):
            raise B24Error(_problem_text("getContact", resp))
        c = resp.parsed
        parts = [v for v in (c.last_name, c.name, c.second_name) if not isinstance(v, Unset) and v]
        fio = " ".join(_fix_case(x) for x in parts).strip()
        phone = next((p.value.strip() for p in c.phones if p.value), "")
        return {"fio": fio, "phone": phone, "contact_id": contact_id}

    def deal_contact(self, deal_id: int) -> dict:
        """ФИО и телефон первого контакта сделки."""
        item = (self.get_deal(deal_id).get("result", {}) or {}).get("item", {}) or {}
        ids = item.get("contactIds") or []
        cid = item.get("contactId") or (ids[0] if ids else None)
        if not cid:
            return {"fio": "", "phone": "", "contact_id": None}
        return self.contact_info(int(cid))

    # ---------- запись ----------
    def update_deal_stage(self, deal_id: int, stage: str, verify_idempotent: bool = True,
                          attempt: int = 1) -> dict:
        """Переводит сделку на стадию (PATCH /v1/deals/{id}/stage) с ключом идемпотентности.

        Ответ — в форме прямого клиента: {"result": True, ...} или словарь ошибки.
        504 outcome_unknown и обрыв после отправки не повторяются: стадия сверяется
        чтением сделки (AGENTS.md §8); не совпала — {"error": "outcome_unknown"}.
        attempt — номер попытки в ключе: после outcome_unknown следующая попытка
        идёт с новым ключом (шлюз хранит 504 под старым ключом 24 ч).
        """
        import httpx
        from bitrix_gateway.api.deal_writes import update_deal_stage
        from bitrix_gateway.models import StageUpdate, StageUpdateResult

        key = idempotency_key(deal_id, "move-stage-" + stage.replace(":", "-"), attempt)
        try:
            resp = update_deal_stage.sync_detailed(
                int(deal_id), client=self.client, body=StageUpdate(stage_id=stage),
                idempotency_key=key, x_request_id=_request_id())
        except (httpx.ConnectError, httpx.ConnectTimeout, httpx.PoolTimeout) as exc:
            # Запрос до шлюза не дошёл — записи точно не было.
            return {"_conn_error": f"bitrix-gateway недоступен ({type(exc).__name__})"}
        except httpx.HTTPError:
            resp = None  # таймаут или обрыв после отправки — исход неизвестен

        if resp is not None and isinstance(resp.parsed, StageUpdateResult):
            return {"result": True, "deal_id": int(deal_id), "stage": stage,
                    "idempotent_recovered": bool(resp.parsed.verified_after_error)}
        if resp is not None and resp.status_code != 504:
            return _error_dict(resp)

        if verify_idempotent:
            g = self.get_deal(deal_id)
            item = (g.get("result", {}) or {}).get("item", {}) or {}
            if (item.get("stageId") or "") == stage:
                return {"result": True, "idempotent_recovered": True,
                        "deal_id": int(deal_id), "stage": stage}
        return {"error": "outcome_unknown", "_http": 504,
                "error_description": f"исход перевода в {stage} неизвестен, стадия не подтверждена"}

    # ---------- отчёты: статистика продаж и диагностика (тот же интерфейс у B24Client) ----------
    def deal_categories(self) -> list[dict]:
        """Воронки как [{"id": int, "name": str}] (listCategories)."""
        from bitrix_gateway.api.catalog import list_categories
        from bitrix_gateway.models import CategoryList

        resp = self._read(lambda: list_categories.sync_detailed(
            client=self.client, x_request_id=_request_id()))
        if not isinstance(resp.parsed, CategoryList):
            raise _read_error("listCategories", resp)
        return [{"id": int(c.id), "name": c.name} for c in resp.parsed.items]

    def category_ids(self) -> list[int]:
        """Воронки сделок портала (основная — 0 — всегда в начале)."""
        ids = [c["id"] for c in self.deal_categories()]
        if 0 not in ids:
            ids.insert(0, 0)
        return ids

    def category_deals(self, category: int, select: list[str], hard_limit: int = 20000) -> list[dict]:
        """Все сделки воронки (listDeals, страницы по 500), новые сначала; поля — как у портала.

        select у шлюза — `explode: false` (одно значение через запятую), а сгенерированный клиент
        повторяет ключ на каждый элемент списка, и шлюз ответил бы 400: передаём одну строку.

        Воронка не разрешена политикой шлюза — B24Forbidden; другие ошибки — B24Error."""
        from bitrix_gateway.api.deals import list_deals
        from bitrix_gateway.models import DealList, ListDealsOrder
        from bitrix_gateway.types import UNSET

        out: list[dict] = []
        cursor: Any = UNSET
        while len(out) < hard_limit:
            cur = cursor
            resp = self._read(lambda: list_deals.sync_detailed(
                client=self.client, category_id=category, select=[",".join(select)],
                order=ListDealsOrder.ID_DESC, limit=500, cursor=cur, x_request_id=_request_id()))
            if not isinstance(resp.parsed, DealList):
                raise _read_error("listDeals", resp)
            out.extend(_raw_item(d) for d in resp.parsed.items)
            nxt = resp.parsed.next_cursor
            if not isinstance(nxt, str) or not nxt:
                break
            cursor = nxt
        return out[:hard_limit]

    def deal_product_rows(self, deal_id: int) -> list[dict]:
        """Товарные позиции сделки (listDealProductRows): PRODUCT_NAME, PRICE (число), QUANTITY."""
        from bitrix_gateway.api.deals import list_deal_product_rows
        from bitrix_gateway.models import ProductRowList

        resp = self._read(lambda: list_deal_product_rows.sync_detailed(
            int(deal_id), client=self.client, x_request_id=_request_id()))
        if not isinstance(resp.parsed, ProductRowList):
            raise _read_error("listDealProductRows", resp)
        return [{"PRODUCT_NAME": r.product_name, "PRICE": float(Decimal(r.price)),
                 "QUANTITY": float(r.quantity)} for r in resp.parsed.items]

    def crm_access(self) -> tuple[bool, str]:
        """Право crm у вебхука шлюза: справочник воронок читается (crm.category.list требует crm)."""
        try:
            n = len(self.deal_categories())
        except B24Error as exc:
            return False, f"справочник воронок через bitrix-gateway не прочитан: {exc}"
        return True, f"crm есть (bitrix-gateway: воронок {n})"

    def count_stage(self, category: int, stage: str) -> int:
        """Сколько сделок на стадии (одна страница до 50, как у list_deal_items)."""
        return len(self.list_deal_items(category, [stage], PORTAL_PAGE))

    def stage_writable(self) -> bool:
        """Поле stageId сделки доступно для записи (listDealFields)."""
        from bitrix_gateway.api.catalog import list_deal_fields
        from bitrix_gateway.models import FieldMetaList

        resp = self._read(lambda: list_deal_fields.sync_detailed(
            client=self.client, x_request_id=_request_id()))
        if not isinstance(resp.parsed, FieldMetaList):
            raise _read_error("listDealFields", resp)
        return any(f.code == "stageId" and not f.is_read_only for f in resp.parsed.items)

    # ---------- проверка при старте ----------
    def probe(self) -> tuple[str, str]:
        """Пробное чтение справочника воронок: ("", "") — шлюз принял токен,
        ("error", текст) — ошибка настройки, ("warn", текст) — шлюз недоступен."""
        from bitrix_gateway.api.catalog import list_categories

        try:
            resp = self._read(lambda: list_categories.sync_detailed(
                client=self.client, x_request_id=_request_id()))
        except B24Error as exc:
            return "warn", f"{exc}; проверка токена отложена до первого запроса"
        if resp.status_code == 200:
            return "", ""
        if resp.status_code == 401:
            return "error", (f"bitrix-gateway отклонил {ENV_TOKEN} (401): у шлюза не задан "
                             f"BITRIX_GW_TOKEN_PARKING или значения различаются")
        if resp.status_code == 403:
            return "error", ("bitrix-gateway: политика вызывающего parking не разрешает "
                             "listCategories (403) — проверьте policy.yaml шлюза")
        return "warn", _problem_text("listCategories", resp)

    def _read(self, call: Any) -> Any:
        import httpx

        try:
            return call()
        except httpx.HTTPError as exc:
            raise B24Error(f"bitrix-gateway недоступен ({type(exc).__name__})") from None


def _raw_item(deal: Any) -> dict:
    """Сделка шлюза → сырые поля портала (как у crm.item.list с useOriginalUfNames=Y)."""
    item = dict(deal.fields.to_dict())
    item.setdefault("id", deal.id)
    item.setdefault("title", deal.title)
    item.setdefault("categoryId", deal.category_id)
    item.setdefault("stageId", deal.stage_id)
    # created_at у шлюза — отдельное поле модели (не в fields); приводим к имени портала.
    if "createdTime" not in item and "CREATED_TIME" not in item:
        item["createdTime"] = deal.created_at.isoformat()
    if "contactIds" not in item and "contactId" not in item:
        item["contactIds"] = list(deal.contact_ids)
    return item


def _problem_code(resp: Any) -> str:
    code = getattr(resp.parsed, "code", None)
    return code if isinstance(code, str) else f"http_{resp.status_code}"


def _read_error(op: str, resp: Any) -> B24Error:
    """Ответ шлюза не тот, что ждали: 403 политики — B24Forbidden, остальное — B24Error."""
    if resp.status_code == 403:
        return B24Forbidden(_problem_text(op, resp))
    return B24Error(_problem_text(op, resp))


def _problem_text(op: str, resp: Any) -> str:
    title = getattr(resp.parsed, "title", None)
    suffix = f": {title}" if isinstance(title, str) and title else ""
    return f"bitrix-gateway {op}: {resp.status_code} {_problem_code(resp)}{suffix}"


def _error_dict(resp: Any) -> dict:
    """Ошибка шлюза в форме ответа прямого клиента (error/error_description/_http)."""
    title = getattr(resp.parsed, "title", None)
    detail = getattr(resp.parsed, "detail", None)
    text = " — ".join(x for x in (title, detail) if isinstance(x, str) and x)
    return {"error": _problem_code(resp), "error_description": text or f"HTTP {resp.status_code}",
            "_http": resp.status_code}


_SHARED: B24GatewayClient | None = None
_SHARED_LOCK = threading.Lock()


def shared_client() -> B24GatewayClient:
    """Один клиент на процесс (пул соединений httpx); пересоздаётся при смене настроек."""
    global _SHARED
    cfg = GatewayConfig.from_env()
    with _SHARED_LOCK:
        if _SHARED is None or _SHARED.cfg != cfg:
            _SHARED = B24GatewayClient(cfg)
        return _SHARED


def check_config(probe: bool = True) -> tuple[list[str], list[str]]:
    """(ошибки, предупреждения) настройки режима gateway для проверки при старте."""
    errors: list[str] = []
    warnings: list[str] = []
    try:
        cli = shared_client()
    except GatewayConfigError as exc:
        return [str(exc)], warnings
    if os.environ.get("B24_WRITE_WHITELIST", "").strip():
        warnings.append("B24_WRITE_WHITELIST в режиме gateway не применяется: перенеси список в deal_ids "
                        "политики шлюза (вызывающий parking)")
    if probe:
        level, text = cli.probe()
        if level == "error":
            errors.append(text)
        elif level == "warn":
            warnings.append(text)
    return errors, warnings
