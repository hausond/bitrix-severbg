#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
ktotam.py — клиент платформы «КТО-ТАМ» (kto-tam.com): коды доступа, жильцы, дерево объектов.

Платформа — веб-приложение (REST JSON + сессионная cookie `session`), к ней по SIP
подключаются панели домофонов (SIP НЕ трогаем — только HTTPS-API платформы).

Используемые эндпоинты (проверено на живой платформе):
  вход:      POST /users/operator/login/           JSON {username, password, remember}
  сессия:    POST /users/operator/is_login/
  дерево:    POST /tree/                            form {operation: get_all_nodes}
  коды:      POST /access/operator/get_door_codes_list/  JSON {offset,limit,building_id|device_id,...}
  сгенерир.: POST /access/operator/generate_door_code/   JSON {apartment_number, building_id|device_id}
  жильцы:    GET  /users/operator/find_residents?offset&limit&fio&device_id

Режим — ТОЛЬКО ЧТЕНИЕ (на этом этапе): просмотр дерева, кодов, жильцов.
Пароль в логи не пишется; значения кодов — секрет (наружу — только администратору).
"""
from __future__ import annotations

import http.cookiejar
import json
import ssl
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from typing import Any

# Схема: drive → group → street → house → intercom*
_TREE_TYPES = {"drive", "group", "street", "house",
               "intercom", "intercom_protected", "intercom_ds",
               "intercom_mifare", "intercom_mifare_protected"}


class KtoTamError(Exception):
    """КТО-ТАМ недоступен или ответил ошибкой. Текст — без секретов."""

    def __init__(self, message: str, code: str = "") -> None:
        super().__init__(message)
        self.code = code


class KtoTamClient:
    """Клиент КТО-ТАМ с сессией. Потокобезопасная ленивая авторизация."""

    def __init__(self, base_url: str, login: str, password: str,
                 timeout: float = 30.0) -> None:
        self.base_url = (base_url or "https://kto-tam.com").rstrip("/")
        self.login = login
        self.password = password
        self.timeout = timeout
        self._lock = threading.Lock()
        self._logged_in = False
        self._ctx = ssl.create_default_context()
        # Платформы с самоподписанным сертификатом: не валим соединение (только внутренняя сеть).
        self._ctx.check_hostname = False
        self._ctx.verify_mode = ssl.CERT_NONE
        self._jar = http.cookiejar.CookieJar()
        self._opener = urllib.request.build_opener(
            urllib.request.HTTPSHandler(context=self._ctx),
            urllib.request.HTTPCookieProcessor(self._jar),
        )

    @property
    def configured(self) -> bool:
        return bool(self.login and self.password)

    # ---------- HTTP ----------
    def _request(self, method: str, path: str, *, json_body: Any = None,
                 form: dict[str, str] | None = None) -> Any:
        url = self.base_url + path
        headers = {
            "Accept": "application/json",
            "User-Agent": "parking-integration",
            "X-Requested-With": "XMLHttpRequest",
            "Referer": self.base_url + "/",
        }
        data: bytes | None = None
        if json_body is not None:
            data = json.dumps(json_body).encode("utf-8")
            headers["Content-Type"] = "application/json; charset=UTF-8"
        elif form is not None:
            data = urllib.parse.urlencode(form).encode("utf-8")
            headers["Content-Type"] = "application/x-www-form-urlencoded; charset=UTF-8"
        req = urllib.request.Request(url, data=data, method=method, headers=headers)
        try:
            with self._opener.open(req, timeout=self.timeout) as r:
                raw = r.read(5_000_000).decode("utf-8", "replace")
        except urllib.error.HTTPError as e:
            raise KtoTamError(f"КТО-ТАМ HTTP {e.code}", code=str(e.code)) from None
        except Exception as exc:  # noqa: BLE001
            raise KtoTamError(f"КТО-ТАМ недоступен: {type(exc).__name__}") from None
        if not raw:
            return None
        try:
            return json.loads(raw)
        except ValueError:
            raise KtoTamError("КТО-ТАМ вернул не-JSON") from None

    def _check(self, resp: Any) -> Any:
        """Проверяет success/ошибку платформы и возвращает data."""
        if isinstance(resp, dict):
            if resp.get("success") in (1, "1"):
                return resp.get("data")
            code = str(resp.get("errorcode") or "")
            if code:
                raise KtoTamError(f"КТО-ТАМ: {code}", code=code)
        return resp

    # ---------- сессия ----------
    def login_(self) -> None:
        """Вход оператора. Повторный вход — по флагу/при истечении сессии."""
        if not self.configured:
            raise KtoTamError("не заданы КТОТАМ-логин/пароль")
        resp = self._request("POST", "/users/operator/login/",
                             json_body={"username": self.login, "password": self.password,
                                        "remember": False})
        data = self._check(resp)
        if not isinstance(data, dict) or not data.get("user_id"):
            raise KtoTamError("КТО-ТАМ: вход не выполнен")
        self._logged_in = True
        self._session = {k: data.get(k) for k in ("user_id", "org_id", "org_name", "group_name")}

    def _ensure(self) -> None:
        with self._lock:
            if not self._logged_in:
                self.login_()

    def _call(self, method: str, path: str, **kw: Any) -> Any:
        self._ensure()
        try:
            return self._check(self._request(method, path, **kw))
        except KtoTamError as e:
            if e.code in ("NotAuthorized", "NotAuthorizedForThisOperation", "SessionExpired"):
                with self._lock:
                    self._logged_in = False
                self._ensure()
                return self._check(self._request(method, path, **kw))
            raise

    # ---------- чтение ----------
    def whoami(self) -> dict[str, Any]:
        data = self._call("POST", "/users/operator/is_login/", json_body={})
        return {"is_login": bool(isinstance(data, dict) and data.get("is_login")),
                "session": getattr(self, "_session", {})}

    def tree(self) -> list[dict[str, Any]]:
        """Дерево объектов: улицы → дома → устройства (drive/street/house/intercom*)."""
        data = self._call("POST", "/tree/", form={"operation": "get_all_nodes"})
        return data if isinstance(data, list) else []

    @staticmethod
    def _as_int(v: Any) -> int | None:
        """Платформа принимает building_id/device_id ТОЛЬКО числами (внутренние idi)."""
        try:
            return int(str(v).strip())
        except (TypeError, ValueError):
            return None

    def door_codes(self, *, offset: int = 0, limit: int = 100, building_id: Any = "",
                   device_id: Any = "", apartment_number: str = "",
                   fullname: str = "", door_code: str = "") -> list[dict[str, Any]]:
        """Список кодов дверей (по объекту/квартире/жильцу/коду).

        building_id/device_id — ЧИСЛОВЫЕ внутренние id (`attr.idi` из дерева), НЕ node-id.
        """
        body: dict[str, Any] = {"offset": offset, "limit": limit}
        bid, did = self._as_int(building_id), self._as_int(device_id)
        if bid is not None:
            body["building_id"] = bid
        if did is not None:
            body["device_id"] = did
        if apartment_number:
            body["apartment_number"] = apartment_number
        if fullname:
            body["fullname"] = fullname
        if door_code:
            body["door_code"] = door_code
        data = self._call("POST", "/access/operator/get_door_codes_list/", json_body=body)
        if isinstance(data, dict):
            return data.get("list") or []
        return data if isinstance(data, list) else []

    def apartments(self, *, device_id: Any = "", building_id: Any = "",
                   offset: int = 0, limit: int = 500) -> list[dict[str, Any]]:
        """Все квартиры устройства/дома с жильцами (ФИО/телефон) и activation_password."""
        body: dict[str, Any] = {"offset": offset, "limit": limit}
        bid, did = self._as_int(building_id), self._as_int(device_id)
        if bid is not None:
            body["building_id"] = bid
        if did is not None:
            body["device_id"] = did
        data = self._call("POST", "/building/operator/apartments_list/", json_body=body)
        if isinstance(data, dict):
            return data.get("list") or []
        return data if isinstance(data, list) else []

    def residents(self, *, fio: str = "", device_id: Any = "",
                  offset: int = 0, limit: int = 50) -> list[dict[str, Any]]:
        """Поиск жильцов по ФИО (и, при наличии, по устройству). device_id — числовой idi."""
        q: dict[str, Any] = {"offset": offset, "limit": limit}
        if fio:
            q["fio"] = fio
        did = self._as_int(device_id)
        if did is not None:
            q["device_id"] = did
        path = "/users/operator/find_residents?" + urllib.parse.urlencode(q)
        data = self._call("GET", path)
        if isinstance(data, dict):
            return data.get("list") or []
        return data if isinstance(data, list) else []

    # ---------- изменение (правка жильца, удаление собственника) ----------
    def update_resident(self, *, apartment_id: Any, user_id: Any, apartment_number: Any,
                        lastname: str = "", firstname: str = "", patronymic: str = "",
                        phone: str = "", sip_monitor_id: str = "",
                        sip_monitor_username: str = "", sip_monitor_mac: str = "") -> dict[str, Any]:
        """Правка данных жильца (как кнопка «Сохранить» в КТО-ТАМ)."""
        body: dict[str, Any] = {
            "apartment_id": self._as_int(apartment_id),
            "user_id": self._as_int(user_id),
            "apartment_number": self._as_int(apartment_number),
            "lastname": lastname,
            "firstname": firstname,
            "patronymic": patronymic,
            "phone": phone or "",
            "sip_monitor_id": sip_monitor_id or "",
            "sip_monitor_username": sip_monitor_username or "",
            "sip_monitor_mac": sip_monitor_mac or "",
        }
        data = self._call("POST", "/building/operator/update_resident/", json_body=body)
        return {"ok": True, "data": data}

    def deactivate_apartment(self, *, apartment_id: Any) -> dict[str, Any]:
        """Удаление собственника (кнопка «Удалить собственника» = deactivate_apartment)."""
        body = {"apartment_id": self._as_int(apartment_id)}
        data = self._call("POST", "/building/operator/deactivate_apartment/", json_body=body)
        return {"ok": True, "data": data}


# ---------- разбор дерева ----------
def flatten_tree(nodes: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """Дерево → плоский список устройств: улица/дом/подъезд/тип/ids.

    Узлы платформы плоские (с parent); собираем иерархию и выводим устройства.
    """
    by_id: dict[str, dict[str, Any]] = {}
    for n in nodes:
        nid = str(n.get("id", "")).replace("node_", "")
        by_id[nid] = n

    def parent_key(n: dict[str, Any]) -> str:
        p = n.get("parent") or (n.get("attr") or {}).get("parent")
        return str(p or "").replace("node_", "")

    def name(n: dict[str, Any]) -> str:
        a = n.get("attr") or {}
        return str(n.get("text") or a.get("name") or a.get("number") or "").strip()

    children: dict[str, list[dict[str, Any]]] = {}
    for n in nodes:
        children.setdefault(parent_key(n), []).append(n)

    out: list[dict[str, Any]] = []

    def idi(n: dict[str, Any]) -> str:
        """Внутренний числовой id узла (attr.idi) — именно его принимает API кодов."""
        return str((n.get("attr") or {}).get("idi") or "").strip()

    def walk(key: str, street: str, house: str, house_id: str, house_idi: str) -> None:
        for n in children.get(key, []):
            nid = str(n.get("id", "")).replace("node_", "")
            nidi = idi(n)
            t = n.get("type")
            if t in ("drive", "group"):
                walk(nid, street, house, house_id, house_idi)
            elif t == "street":
                walk(nid, name(n), "", "", "")
            elif t == "house":
                walk(nid, street, name(n), nid, nidi)
            elif t in _TREE_TYPES and str(t).startswith("intercom"):
                out.append({"street": street, "house": house,
                            "house_id": house_id, "house_idi": house_idi,
                            "entrance": name(n), "device_id": nid, "device_idi": nidi,
                            "type": t, "connected": bool(n.get("is_connected"))})
                walk(nid, street, house, house_id, house_idi)
            else:
                walk(nid, street, house, house_id, house_idi)

    roots = [k for k in children.keys() if k not in by_id]
    for r in roots:
        walk(r, "", "", "", "")
    return out
