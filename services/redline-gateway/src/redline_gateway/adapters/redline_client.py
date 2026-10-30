"""Клиент REST API камеры Redline (ANPR/LPR) на базе redline_api.py."""

from __future__ import annotations

import contextlib
import gzip
import hashlib
import json
import re
import secrets
import ssl
from http.cookiejar import CookieJar
from typing import Any
from urllib.error import HTTPError, URLError
from urllib.request import HTTPCookieProcessor, HTTPSHandler, Request, build_opener

API_VERSION = "0.8.0"


def _hash(text: str, algorithm: str) -> str:
    """Хеш по алгоритму Digest (SHA-256 или MD5)."""
    algo = (algorithm or "MD5").upper().replace("-", "")
    if algo == "SHA256":
        return hashlib.sha256(text.encode("utf-8")).hexdigest()
    return hashlib.md5(text.encode("utf-8"), usedforsecurity=False).hexdigest()


def parse_www_authenticate(header: str) -> tuple[str, dict[str, str]]:
    """Разбирает заголовок 'Digest realm=..., nonce=..., qop=auth'."""
    if not header:
        return "", {}
    scheme = header.split(" ", 1)[0] if " " in header else header
    rest = header[len(scheme) :].strip()
    params: dict[str, str] = {}
    for name, val in re.findall(r'(\w+)\s*=\s*"([^"]*)"', rest):
        params[name.lower()] = val
    for name, val in re.findall(r'(\w+)\s*=\s*([^,\s"]+)', rest):
        params.setdefault(name.lower(), val)
    return scheme, params


def build_digest_header(
    method: str,
    uri: str,
    user: str,
    password: str,
    params: dict[str, str],
    userhash_mode: str = "off",
) -> str:
    """Формирует заголовок Authorization (RFC 2617/7616) как в web-клиенте Redline."""
    realm = params.get("realm", "")
    nonce = params.get("nonce", "")
    qop = params.get("qop", "")
    opaque = params.get("opaque")
    algorithm = params.get("algorithm", "MD5")
    challenge_userhash = str(params.get("userhash", "")).lower() == "true"
    userhash = challenge_userhash if userhash_mode == "auto" else (userhash_mode == "on")

    if userhash:
        sent_user = _hash(f"{user}:{realm}", algorithm)
        ha1 = _hash(f"{sent_user}:{realm}:{password}", algorithm)
    else:
        sent_user = user
        ha1 = _hash(f"{user}:{realm}:{password}", algorithm)
    ha2 = _hash(f"{method}:{uri}", algorithm)

    nc = "00000001"
    cnonce = secrets.token_hex(8)

    if qop:
        response = _hash(f"{ha1}:{nonce}:{nc}:{cnonce}:{qop}:{ha2}", algorithm)
    else:
        response = _hash(f"{ha1}:{nonce}:{ha2}", algorithm)

    parts = [
        f'username="{sent_user}"',
        f'realm="{realm}"',
        f'nonce="{nonce}"',
        f'uri="{uri}"',
        f'response="{response}"',
    ]
    if opaque:
        parts.append(f'opaque="{opaque}"')
    if algorithm:
        parts.append(f'algorithm="{algorithm}"')
    if qop:
        parts.append(f"qop={qop}")
        parts.append(f"nc={nc}")
        parts.append(f'cnonce="{cnonce}"')
    return "Digest " + ", ".join(parts)


class HttpResult:
    """Результат HTTP-запроса к камере."""

    def __init__(self, status: int | None, headers: dict[str, str], body: bytes) -> None:
        self.status = status
        self.headers = {k.lower(): v for k, v in headers.items()}
        self.body = body

    def json(self) -> dict[str, Any]:
        text = self.body.decode("utf-8", errors="replace")
        try:
            val = json.loads(text)
            return val if isinstance(val, dict) else {"_raw": val}
        except json.JSONDecodeError:
            return {"_raw": text}


class RedlineClient:
    """Клиент протокола управления камерой Redline."""

    def __init__(
        self,
        host: str,
        port: int = 80,
        https: bool = False,
        timeout: float = 10.0,
        userhash_mode: str = "off",
        token: str | None = None,
        session_cookie: str | None = None,
    ) -> None:
        scheme = "https" if https else "http"
        self.base = f"{scheme}://{host}:{port}"
        self.timeout = timeout
        self.userhash_mode = userhash_mode
        self.token = token
        self.session_cookie = session_cookie

        ctx = ssl.create_default_context()
        ctx.check_hostname = False
        ctx.verify_mode = ssl.CERT_NONE
        self.cookies = CookieJar()
        self.opener = build_opener(HTTPSHandler(context=ctx), HTTPCookieProcessor(self.cookies))

    def _send(self, url: str, body: bytes, headers: dict[str, str]) -> HttpResult:
        req = Request(url, data=body, headers=headers, method="POST")  # noqa: S310
        try:
            with self.opener.open(req, timeout=self.timeout) as resp:
                raw = resp.read(4_000_000)
                if "gzip" in resp.headers.get("Content-Encoding", "").lower():
                    with contextlib.suppress(Exception):
                        raw = gzip.decompress(raw)
                return HttpResult(resp.status, dict(resp.headers), raw)
        except HTTPError as err:
            raw = b""
            with contextlib.suppress(Exception):
                raw = err.read()
            return HttpResult(err.code, dict(err.headers or {}), raw)
        except (URLError, ssl.SSLError, ConnectionError, TimeoutError, OSError) as err:
            return HttpResult(None, {}, str(err).encode("utf-8"))

    def post(
        self,
        path: str,
        data: dict[str, Any] | None,
        user: str | None = None,
        password: str | None = None,
        extra: dict[str, Any] | None = None,
    ) -> HttpResult:
        """POST /API/<path>. При 401 выполняет Digest-авторизацию."""
        url = f"{self.base}/API/{path}"
        uri = f"/API/{path}"
        payload: dict[str, Any] = {"version": API_VERSION, "data": data if data is not None else {}}
        if extra:
            payload.update(extra)
        body = json.dumps(payload).encode("utf-8")

        base_headers = {"Content-Type": "application/json", "Accept": "application/json"}
        if self.token:
            base_headers["X-csrftoken"] = self.token
        if self.session_cookie:
            base_headers["Cookie"] = self.session_cookie

        result = self._send(url, body, dict(base_headers))

        if result.status == 401 and user is not None:
            www = result.headers.get("www-authenticate", "")
            scheme, params = parse_www_authenticate(www)
            if scheme.lower() == "digest" and params:
                auth = build_digest_header(
                    "POST", uri, user, password or "", params, self.userhash_mode
                )
                headers = dict(base_headers)
                headers["Authorization"] = auth
                result = self._send(url, body, headers)

        return result

    def login(self, user: str, password: str) -> HttpResult:
        """Вход в камеру через Web/Login."""
        result = self.post("Web/Login", {}, user=user, password=password)
        tok = result.headers.get("x-csrftoken")
        if tok:
            self.token = tok.split(",")[0].strip()
        sc = result.headers.get("set-cookie")
        if sc:
            self.session_cookie = sc.split(";")[0].strip()
        return result

    def ai(self, msg_type: str, data: dict[str, Any]) -> HttpResult:
        """Вызов транспорта AI: POST /API/AI/<msgType>."""
        return self.post("AI/" + msg_type, data, extra={"msgType": msg_type})

    def plate_groups(self) -> HttpResult:
        """Проверка доступности групп (используется для проверки сессии)."""
        return self.ai(
            "PlateGroup/Get",
            {"MsgId": "", "DefaultVal": 0, "SimpleInfo": 0, "GroupsId": []},
        )

    def plates_get_id(self, grp_ids: list[int] | None = None) -> HttpResult:
        """Полный список номеров группы (AddedPlates/GetId)."""
        return self.ai(
            "AddedPlates/GetId",
            {"MsgId": "", "PlateInfo": [], "GrpId": grp_ids or []},
        )

    def plates_get_by_id(self, plate_ids: list[str]) -> HttpResult:
        """Детали номеров по их идентификаторам (AddedPlates/GetById)."""
        return self.ai("AddedPlates/GetById", {"MsgId": "", "PlatesId": plate_ids})

    def plates_add(self, plate_infos: list[dict[str, Any]]) -> HttpResult:
        """Добавление номеров (Plates/Add)."""
        return self.ai("Plates/Add", {"MsgId": "", "PlateInfo": plate_infos})

    def plates_modify(self, plate_infos: list[dict[str, Any]]) -> HttpResult:
        """Изменение номеров (Plates/Modify)."""
        return self.ai("Plates/Modify", {"MsgId": "", "PlateInfo": plate_infos})

    def plates_remove(self, plate_infos: list[dict[str, Any]]) -> HttpResult:
        """Удаление номеров (Plates/Remove)."""
        return self.ai("Plates/Remove", {"MsgId": "", "PlateInfo": plate_infos})
