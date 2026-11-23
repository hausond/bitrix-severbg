#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
b24_client.py — клиент REST API Битрикс24 (облако) для домофонии, только stdlib.

Прямой клиент домофонии (в стиле прежних парковок). Транспорт выбирает make_client():
B24_TRANSPORT=direct (по умолчанию) — этот клиент по своему вебхуку; B24_TRANSPORT=gateway —
B24GatewayClient поверх clients/python/bitrix_gateway (bitrix-gateway).

Вебхук берётся из переменной окружения B24_WEBHOOK_URL или из файла .env
(строка B24_WEBHOOK_URL=...). Вебхук — секрет: не логируется и не печатается
(в выводе маскируется).

Использование:
    py -3 scripts/b24_client.py --env <путь_к_.env> profile
    py -3 scripts/b24_client.py --env <путь_к_.env> check --category 1
"""

from __future__ import annotations

import json
import os
import ssl
import sys
import threading
import time
from typing import Any
from urllib.error import HTTPError, URLError
from urllib.request import Request, build_opener, HTTPSHandler


def _fix_case(word: str) -> str:
    """«ирина» → «Ирина» (в Битриксе часть имён введена в нижнем регистре)."""
    w = (word or "").strip()
    if not w:
        return ""
    return w[:1].upper() + w[1:]


def _contact_id(item: dict) -> int | None:
    """Id контакта из сделки (учитывает разные варианты полей)."""
    cid = item.get("contactId") or item.get("CONTACT_ID")
    if cid:
        return cid
    cids = item.get("contactIds") or []
    return cids[0] if cids else None


def setup_console() -> None:
    for stream in (sys.stdout, sys.stderr):
        try:
            stream.reconfigure(encoding="utf-8")  # type: ignore[attr-defined]
        except Exception:
            pass


def load_webhook(env_path: str | None = None) -> str:
    """Возвращает URL вебхука: из окружения или из .env."""
    url = os.environ.get("B24_WEBHOOK_URL", "").strip()
    if url:
        return url
    candidates: list[str] = [env_path] if env_path else []
    if env_file := os.environ.get("ENV_FILE", "").strip():
        candidates.append(env_file)
    here = os.path.dirname(os.path.abspath(__file__))
    candidates.extend([
        os.path.join(os.getcwd(), ".env"),
        os.path.abspath(os.path.join(here, "..", ".env")),
        os.path.abspath(os.path.join(here, "..", "..", ".env")),
    ])
    for path in candidates:
        if not path or not os.path.isfile(path):
            continue
        try:
            with open(path, encoding="utf-8", errors="replace") as fh:
                for line in fh:
                    line = line.strip()
                    if line.startswith("#") or "=" not in line:
                        continue
                    key, _, val = line.partition("=")
                    if key.strip() == "B24_WEBHOOK_URL":
                        val = val.strip().strip('"').strip("'")
                        if val:
                            return val
        except OSError:
            continue
    return ""


def mask(url: str) -> str:
    if "//" in url:
        head = url.split("//", 1)[1]
        host = head.split("/", 1)[0]
        return "https://" + host + "/rest/***/***/"
    return "***"


class B24Error(Exception):
    """Чтение из Битрикс24 не удалось (портал, сеть или шлюз). Текст — без ПДн и секретов."""


class TokenBucketRateLimiter:
    """Потокобезопасный ограничитель частоты запросов (Token Bucket Rate Limiter).

    По умолчанию:
      - rate = 2.0 (строго не более 2 запросов в секунду на портал Битрикс24)
      - capacity = 2.0 (всплеск не более 2 запросов)
    """

    def __init__(self, rate: float = 2.0, capacity: float = 2.0) -> None:
        self.rate = float(rate)
        self.capacity = float(capacity)
        self.tokens = float(capacity)
        self.last_update = time.monotonic()
        self.lock = threading.Lock()

    def acquire(self, tokens: float = 1.0, timeout: float = 30.0) -> bool:
        """Ожидает доступности токена и резервирует его.
        Возвращает True при успехе, False при превышении таймаута."""
        deadline = time.monotonic() + timeout
        while True:
            with self.lock:
                now = time.monotonic()
                elapsed = now - self.last_update
                self.last_update = now
                self.tokens = min(self.capacity, self.tokens + elapsed * self.rate)

                if self.tokens >= tokens:
                    self.tokens -= tokens
                    return True

                needed = tokens - self.tokens
                wait_time = needed / self.rate

            now_monotonic = time.monotonic()
            if now_monotonic + wait_time > deadline:
                return False
            time.sleep(min(wait_time, max(0.01, deadline - now_monotonic)))

    def current_tokens(self) -> float:
        """Текущее расчетное количество токенов в корзине."""
        with self.lock:
            now = time.monotonic()
            elapsed = now - self.last_update
            return min(self.capacity, self.tokens + elapsed * self.rate)


# Лимит прямого клиента, запросов/с. Портал — 2 запроса/с на все сервисы вместе;
# пока bitrix-gateway (video-access) работает с лимитом 1, парковкам остаётся 1
# (docs/architecture.md §4, «Переходный лимит Битрикс24»).
DEFAULT_RATE = 1.0
ENV_RATE = "PARKING_B24_RATE"

# Страница crm.item.list портала. list_deal_items читает одну страницу — и напрямую,
# и через шлюз, чтобы оба транспорта видели одни и те же заявки.
PORTAL_PAGE = 50

_DEFAULT_LIMITER: TokenBucketRateLimiter | None = None
_DEFAULT_LIMITER_LOCK = threading.Lock()


def direct_rate() -> float:
    """Лимит прямого клиента из PARKING_B24_RATE (0 < x <= 2), по умолчанию 1."""
    raw = os.environ.get(ENV_RATE, "").strip()
    if not raw:
        return DEFAULT_RATE
    try:
        rate = float(raw)
    except ValueError:
        raise ValueError(f"{ENV_RATE}: ожидается число запросов в секунду") from None
    if not 0 < rate <= 2:
        raise ValueError(f"{ENV_RATE}: допустимо больше 0 и не больше 2")
    return rate


def get_default_b24_limiter() -> TokenBucketRateLimiter:
    """Процессный синглтон ограничителя: все экземпляры B24Client в одном процессе
    делят одну квоту. Создаётся при первом обращении — к этому времени .env уже прочитан."""
    global _DEFAULT_LIMITER
    with _DEFAULT_LIMITER_LOCK:
        if _DEFAULT_LIMITER is None:
            rate = direct_rate()
            _DEFAULT_LIMITER = TokenBucketRateLimiter(rate=rate, capacity=max(1.0, rate))
        return _DEFAULT_LIMITER


class B24Client:
    def __init__(self, webhook: str, timeout: float = 30.0,
                 rate_limiter: TokenBucketRateLimiter | None = None) -> None:
        if not webhook.endswith("/"):
            webhook += "/"
        self.webhook = webhook
        self.timeout = timeout
        self.limiter = rate_limiter if rate_limiter is not None else get_default_b24_limiter()
        ctx = ssl.create_default_context()
        self.opener = build_opener(HTTPSHandler(context=ctx))

    def call(self, method: str, params: dict | None = None) -> dict:
        """POST {webhook}{method}.json. Возвращает распарсенный JSON (или ошибку).

        Каждый вызов проходит через TokenBucketRateLimiter (лимит <= 2 rps).
        """
        if self.limiter:
            acquired = self.limiter.acquire(1.0, timeout=self.timeout)
            if not acquired:
                return {"_conn_error": "rate_limit_timeout"}

        url = self.webhook + method + ".json"
        body = json.dumps(params or {}).encode("utf-8")
        req = Request(url, data=body,
                      headers={"Content-Type": "application/json"}, method="POST")
        try:
            with self.opener.open(req, timeout=self.timeout) as resp:
                raw = resp.read(16_000_000)
            return json.loads(raw.decode("utf-8", errors="replace"))
        except HTTPError as err:
            try:
                data = json.loads(err.read().decode("utf-8", errors="replace"))
            except Exception:  # noqa: BLE001
                data = {"_http": err.code}
            data.setdefault("_http", err.code)
            return data
        except (URLError, OSError, TimeoutError) as exc:
            return {"_conn_error": str(exc)}

    # ---------- чтение ----------
    def profile(self) -> dict:
        return self.call("profile")

    def categories(self) -> dict:
        return self.call("crm.category.list", {"entityTypeId": 2})

    def list_deals(self, category: int | None = None, stage: str | None = None,
                   limit: int = 50) -> dict:
        filter_: dict = {}
        if category is not None:
            filter_["categoryId"] = category
        if stage:
            filter_["stageId"] = stage
        return self.call("crm.item.list", {
            "entityTypeId": 2, "select": ["*"], "filter": filter_,
            "order": {"id": "DESC"}, "useOriginalUfNames": "Y",
        })

    def list_deal_items(self, category: int, stages: list[str] | None, limit: int) -> list[dict]:
        """Сделки воронки (сырые, с кодами UF_CRM_*), новые сначала.

        Читается одна страница портала (до PORTAL_PAGE сделок), затем — первые limit.
        Ошибка портала или сети — B24Error.
        """
        filter_: dict = {"categoryId": category}
        if stages:
            filter_["@stageId"] = stages
        res = self.call("crm.item.list", {
            "entityTypeId": 2, "select": ["*"], "filter": filter_,
            "order": {"id": "DESC"}, "useOriginalUfNames": "Y",
        })
        if res.get("error") or res.get("_conn_error") or res.get("_http"):
            raise B24Error(str(res.get("error") or res.get("_conn_error") or f"HTTP {res.get('_http')}"))
        items = (res.get("result", {}) or {}).get("items", []) or []
        return items[:limit] if limit else items

    def get_deal(self, deal_id: int) -> dict:
        return self.call("crm.item.get", {
            "entityTypeId": 2, "id": deal_id, "useOriginalUfNames": "Y",
        })

    def get_contact(self, contact_id: int) -> dict:
        return self.call("crm.contact.get", {"id": contact_id})

    def contact_info(self, contact_id: int) -> dict:
        """ФИО, телефон и email контакта по его id.

        ФИО = «Фамилия Имя Отчество» (регистр нормализуется), телефон/email — первый
        из соответствующих мультиполей.
        """
        c = self.get_contact(contact_id)
        ct = (c.get("result", {}) or {}) if isinstance(c, dict) else {}
        parts = [ct.get("LAST_NAME"), ct.get("NAME"), ct.get("SECOND_NAME")]
        fio = " ".join(_fix_case(x) for x in parts if x).strip()
        phone = ""
        for p in (ct.get("PHONE") or []):
            if isinstance(p, dict) and p.get("VALUE"):
                phone = str(p["VALUE"]).strip()
                break
        email = ""
        for p in (ct.get("EMAIL") or []):
            if isinstance(p, dict) and p.get("VALUE"):
                email = str(p["VALUE"]).strip()
                break
        return {"fio": fio, "phone": phone, "email": email, "contact_id": contact_id}

    def deal_contact(self, deal_id: int) -> dict:
        """ФИО и телефон контакта, привязанного к сделке (contactId из сделки)."""
        d = self.get_deal(deal_id)
        item = (d.get("result", {}) or {}).get("item", {}) or {}
        cid = _contact_id(item)
        if not cid:
            return {"fio": "", "phone": "", "email": "", "contact_id": None}
        return self.contact_info(cid)

    def deal_product_rows(self, deal_id: int) -> list[dict]:
        """Товарные позиции сделки: [{"productName", "price", "quantity"}].

        Общий интерфейс с B24GatewayClient.deal_product_rows; ошибки портала/сети — B24Error.
        """
        res = self.call("crm.item.productrow.list",
                        {"filter": {"=ownerType": "D", "=ownerId": deal_id}})
        if res.get("error") or res.get("_conn_error") or res.get("_http"):
            raise B24Error(
                str(res.get("error") or res.get("_conn_error") or f"HTTP {res.get('_http')}"))
        result = res.get("result", {}) or {}
        rows = result.get("productRows") or result.get("items") or []
        return [{"productName": str(r.get("productName") or "").strip(),
                 "price": r.get("price"), "quantity": r.get("quantity")}
                for r in rows]

    def fetch_file(self, deal_id: int, field: str, field_value: Any) -> tuple[bytes, str]:
        """Байты файла из поля-файла сделки и имя для сохранения.

        field_value — значение поля сделки (список файлов с подписанным urlMachine/url).
        Общий интерфейс с B24GatewayClient.fetch_file; ошибка — B24Error.
        """
        if not field_value:
            raise B24Error(f"поле {field} пусто")
        f = field_value[0] if isinstance(field_value, list) else field_value
        if not isinstance(f, dict):
            raise B24Error(f"поле {field}: ожидается файл")
        url = f.get("urlMachine") or f.get("url") or ""
        name = str(f.get("id") or "file")
        if not url:
            raise B24Error(f"поле {field}: нет ссылки на файл")
        import urllib.request  # noqa: PLC0415

        try:
            req = urllib.request.Request(url, headers={"User-Agent": "parking-integration"})
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:  # noqa: S310
                return resp.read(20_000_000), name
        except (URLError, OSError, TimeoutError) as exc:
            raise B24Error(f"файл не скачан: {exc}") from None

    # ---------- запись (нужны расширенные права вебхука) ----------
    def update_deal_stage(self, deal_id: int, stage: str, verify_idempotent: bool = True,
                          attempt: int = 1) -> dict:
        """Переводит стадию сделки в CRM (crm.item.update).

        attempt — номер попытки для ключа идемпотентности шлюза (общий интерфейс
        с B24GatewayClient); прямой клиент его не использует.

        Идемпотентность и защита от дублирования писем жильцам:
          При сетевом таймауте (HTTP 504 / connection timeout / socket drop)
          перед возвратом ошибки автоматически запрашивает фактическое
          состояние сделки через get_deal(). Если стадия уже равна целевой,
          возвращает подтвержденный успех ({"result": True, "idempotent_recovered": True}).
        """
        # 1. Защита от непреднамеренной записи (B24_WRITE_WHITELIST)
        whitelist_raw = os.environ.get("B24_WRITE_WHITELIST", "").strip()
        if whitelist_raw and whitelist_raw != "*":
            allowed_ids = {x.strip() for x in whitelist_raw.split(",") if x.strip()}
            if str(deal_id) not in allowed_ids:
                return {
                    "error": "forbidden_by_whitelist",
                    "error_description": f"Сделка {deal_id} не входит в B24_WRITE_WHITELIST ({whitelist_raw})",
                }

        # 2. Первичный вызов обновления сделки
        res = self.call("crm.item.update", {
            "entityTypeId": 2, "id": deal_id, "fields": {"stageId": stage},
        })

        # 3. Обработка неоднозначного исхода (сетевой таймаут / HTTP 504)
        is_ambiguous = (
            "_conn_error" in res
            or res.get("_http") in (502, 503, 504)
            or "timed out" in str(res.get("_conn_error", "")).lower()
            or "timeout" in str(res.get("error_description", "")).lower()
        )

        if is_ambiguous and verify_idempotent:
            # Не повторяем запись вслепую! Проверяем фактическое состояние в CRM.
            try:
                g = self.get_deal(deal_id)
                item = (g.get("result", {}) or {}).get("item", {}) or {}
                actual_stage = item.get("stageId") or item.get("STAGE_ID") or ""
                if actual_stage == stage:
                    return {
                        "result": True,
                        "idempotent_recovered": True,
                        "deal_id": deal_id,
                        "stage": stage,
                    }
            except Exception:  # noqa: BLE001
                pass

        return res

    def add_comment(self, deal_id: int, text: str) -> dict:
        return self.call("crm.timeline.comment.add", {
            "fields": {"ENTITY_ID": deal_id, "ENTITY_TYPE": "deal", "COMMENT": text},
        })

    def add_email_activity(self, deal_id: int, subject: str, body: str, to: str = "",
                           from_: str = "", contact_id: int | None = None,
                           attempt: int = 1) -> dict:
        """Добавляет письмо (email-активность) в таймлайн сделки.

        crm.activity.add с TYPE_ID=4 (письмо), PROVIDER_ID=CRM_EMAIL —
        как отправленные вручную письма домофонии. Возвращает ответ портала.

        contact_id и attempt — общий интерфейс с B24GatewayClient.add_email_activity
        (шлюзу нужен получатель и номер попытки для ключа идемпотентности); прямой
        клиент адрес берёт из to, а эти параметры не использует.
        """
        fields: dict = {
            "OWNER_TYPE_ID": 2,        # сделка
            "OWNER_ID": deal_id,
            "TYPE_ID": 4,              # письмо
            "PROVIDER_ID": "CRM_EMAIL",
            "SUBJECT": subject,
            "DESCRIPTION": body,
            "DESCRIPTION_TYPE": 3,     # HTML
            "DIRECTION": 2,            # исходящее
            "COMPLETED": "Y",
        }
        if to:
            fields["SETTINGS"] = {"EMAIL": {"TO": [{"VALUE": to}]}}
        if from_:
            fields["SETTINGS"] = {**(fields.get("SETTINGS") or {}),
                                  "EMAIL": {**((fields.get("SETTINGS") or {}).get("EMAIL") or {}),
                                            "FROM": from_}}
        return self.call("crm.activity.add", {"fields": fields})


# ---------- выбор транспорта: напрямую или через bitrix-gateway ----------
ENV_TRANSPORT = "B24_TRANSPORT"
TRANSPORTS = ("direct", "gateway")


def transport() -> str:
    """B24_TRANSPORT: direct (по умолчанию) или gateway."""
    value = os.environ.get(ENV_TRANSPORT, "").strip().lower() or "direct"
    if value not in TRANSPORTS:
        raise ValueError(f"{ENV_TRANSPORT}: ожидается direct или gateway")
    return value


def make_client(env_path: str | None = None) -> Any:
    """Клиент домофонии для текущего транспорта.

    direct — B24Client с вебхуком (B24_WEBHOOK_URL); gateway — B24GatewayClient
    (clients/python/bitrix_gateway). Интерфейс у обоих один: list_deal_items,
    get_deal, contact_info, update_deal_stage, add_email_activity, deal_product_rows.
    """
    if transport() == "gateway":
        from b24_gateway import shared_client  # noqa: E402
        return shared_client()
    return B24Client(load_webhook(env_path))


def check_transport(probe: bool = True) -> tuple[list[str], list[str]]:
    """(ошибки, предупреждения) настройки транспорта — для проверки при старте.

    В режиме gateway проверяются адрес, токен и зависимости клиента, а при probe=True —
    что шлюз принимает токен панели (одно чтение справочника воронок); недоступный
    шлюз — предупреждение. В прямом режиме настройка не проверяется: без вебхука
    домофония всё равно заперта теневым стеком (INTERCOM_ENABLED=false).
    """
    try:
        mode = transport()
    except ValueError as exc:
        return [str(exc)], []
    if mode == "direct":
        return [], []
    from b24_gateway import check_config  # noqa: E402

    return check_config(probe=probe)


def main() -> None:
    setup_console()
    if len(sys.argv) < 2:
        print(__doc__)
        return
    # разбор простых аргументов
    args = sys.argv[1:]
    env_path = None
    if "--env" in args:
        i = args.index("--env")
        env_path = args[i + 1]
        del args[i:i + 2]
    cmd = args[0] if args else "profile"

    hook = load_webhook(env_path)
    if not hook:
        print("Не найден B24_WEBHOOK_URL (в окружении или .env).")
        sys.exit(1)
    print(f"Вебхук: {mask(hook)}")
    cli = B24Client(hook)

    if cmd == "profile":
        res = cli.profile()
        r = res.get("result", {})
        print(json.dumps({
            "id": r.get("ID"), "name": r.get("NAME"), "last_name": r.get("LAST_NAME"),
            "admin": r.get("ADMIN"), "error": res.get("error_description") or res.get("_conn_error"),
        }, ensure_ascii=False, indent=2))
        return

    if cmd == "check":
        cats = cli.categories()
        items = (cats.get("result", {}) or {}).get("categories", [])
        print(f"Воронок: {len(items)}")
        for c in items:
            print(f"  {c.get('id')}: {c.get('name')}")

        cat = 1
        if "--category" in args:
            cat = int(args[args.index("--category") + 1])
        deals = cli.list_deals(category=cat)
        rows = (deals.get("result", {}) or {}).get("items", [])
        print(f"\nЗаявок в воронке {cat} (последние): {len(rows)}")
        # ФИО/телефон не печатаем — только структура полей
        for d in rows[:3]:
            filled = [k for k, v in d.items() if v not in (None, "", [], {})]
            print(f"  сделка id={d.get('id')} stage={d.get('stageId')} полей={len(filled)}")
        if rows:
            contacts = rows[0].get("contactIds") or []
            print(f"  у первой сделки контактов: {len(contacts)}")
            if contacts:
                ct = cli.get_contact(int(contacts[0])).get("result", {})
                print(f"  контакт: ФИО есть={'да' if (ct.get('NAME') or ct.get('LAST_NAME')) else 'нет'}, "
                      f"телефонов={len(ct.get('PHONE') or [])}, email={len(ct.get('EMAIL') or [])}")
        return

    print(f"Неизвестная команда: {cmd}")


if __name__ == "__main__":
    main()
