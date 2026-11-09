"""
redline_api.py — клиент REST API камеры/контроллера Redline (ANPR/LPR).

Протокол восстановлен реверсом web-интерфейса (webpackSPA, apiVersion 0.8.0,
прошивка RL-IP55P-VM-S.FD V21.45.8.2.3.4_230721):

  * Все запросы: POST http(s)://<host>/API/<Endpoint>
  * Тело: JSON {"version":"0.8.0","data":{...}}
  * Логин: POST /API/Web/Login через HTTP-Digest (SHA-256 или MD5);
    токен приходит в заголовке ответа X-csrftoken.
  * Дальнейшие запросы: заголовок X-csrftoken.

Эндпоинты управления номерами:
  PlateGroup/Get|GetId|Add|Remove|Modify
  Plates/Add | Plates/Modify | Plates/Remove | Plates/ChangeGroup
  AddedPlates/GetCount | AddedPlates/GetId | AddedPlates/GetById
  SnapedObjects/SearchPlate
  Login/Range, Web/Login, Web/Logout, Login/DeviceInfo/Get, Login/Heartbeat

Использование:
    python -m parking.adapters.redline_api 11.100.24.18 range
    python -m parking.adapters.redline_api 11.100.24.18 auth-probe
    python -m parking.adapters.redline_api 11.100.24.18 login -U admin -P <CAMERA_PASSWORD>
    python -m parking.adapters.redline_api 11.100.24.18 plates-groups -U admin -P <CAMERA_PASSWORD>
    python -m parking.adapters.redline_api 11.100.24.18 plates-count  -U admin -P <CAMERA_PASSWORD>
    python -m parking.adapters.redline_api 11.100.24.18 call --path Login/TransKey/Get --data "{\\"type\\":[\\"base_salt\\"]}"

Только stdlib.
"""

from __future__ import annotations

import argparse
import gzip
import hashlib
import json
import re
import os
import secrets
import ssl
import sys
from http.cookiejar import CookieJar, MozillaCookieJar
from urllib.error import HTTPError, URLError
from urllib.request import (HTTPCookieProcessor, HTTPSHandler, Request,
                            build_opener)

API_VERSION = "0.8.0"


def setup_console() -> None:
    for stream in (sys.stdout, sys.stderr):
        try:
            stream.reconfigure(encoding="utf-8")  # type: ignore[attr-defined]
        except Exception:  # noqa: BLE001
            pass


def _hash(text: str, algorithm: str) -> str:
    """хеш по алгоритму Digest (SHA-256 -> sha256, иначе md5)."""
    algo = (algorithm or "MD5").upper().replace("-", "")
    if algo == "SHA256":
        return hashlib.sha256(text.encode("utf-8")).hexdigest()
    return hashlib.md5(text.encode("utf-8")).hexdigest()


def parse_www_authenticate(header: str) -> tuple[str, dict]:
    """Разбирает 'Digest realm=\"..\", nonce=\"..\", qop=\"auth\", ...'."""
    if not header:
        return "", {}
    scheme = header.split(" ", 1)[0] if " " in header else header
    rest = header[len(scheme):].strip()
    params: dict[str, str] = {}
    for name, val in re.findall(r'(\w+)\s*=\s*"([^"]*)"', rest):
        params[name.lower()] = val
    for name, val in re.findall(r'(\w+)\s*=\s*([^,\s"]+)', rest):
        params.setdefault(name.lower(), val)
    return scheme, params


def build_digest_header(method: str, uri: str, user: str, password: str,
                        params: dict, userhash_mode: str = "auto") -> str:
    """Формирует заголовок Authorization (RFC 2617/7616) как в web-клиенте.

    userhash_mode: "auto" (как в challenge), "on" (всегда хешировать username),
    "off" (всегда отправлять обычный username).
    """

    realm = params.get("realm", "")
    nonce = params.get("nonce", "")
    qop = params.get("qop", "")
    opaque = params.get("opaque")
    algorithm = params.get("algorithm", "MD5")  # нет algorithm => MD5
    challenge_userhash = str(params.get("userhash", "")).lower() == "true"
    userhash = challenge_userhash if userhash_mode == "auto" else (userhash_mode == "on")

    # При userhash=true отправляется хеш имени, и HA1 строится по нему (RFC 7616).
    if userhash:
        sent_user = _hash(f"{user}:{realm}", algorithm)
        ha1 = _hash(f"{sent_user}:{realm}:{password}", algorithm)
    else:
        sent_user = user
        ha1 = _hash(f"{user}:{realm}:{password}", algorithm)
    ha2 = _hash(f"{method}:{uri}", algorithm)

    nc = "00000001"
    cnonce = secrets.token_hex(8)  # 16 hex-символов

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
        parts.append(f'qop={qop}')
        parts.append(f"nc={nc}")
        parts.append(f'cnonce="{cnonce}"')
    return "Digest " + ", ".join(parts)


class HttpResult:
    def __init__(self, status: int | None, headers: dict, body: bytes) -> None:
        self.status = status
        self.headers = {k.lower(): v for k, v in headers.items()}
        self.body = body

    def json(self) -> dict:
        text = self.body.decode("utf-8", errors="replace")
        try:
            return json.loads(text)
        except json.JSONDecodeError:
            return {"_raw": text}


class RedlineClient:
    def __init__(self, host: str, port: int, https: bool, timeout: float,
                 userhash_mode: str = "auto", debug: bool = False,
                 session_path: str | None = None,
                 in_memory_session: dict | None = None) -> None:
        scheme = "https" if https else "http"
        self.base = f"{scheme}://{host}:{port}"
        self.timeout = timeout
        self.userhash_mode = userhash_mode
        self.debug = debug
        self.session_path = session_path
        self.in_memory_session = in_memory_session
        self.token: str | None = None
        self.session_cookie: str | None = None
        ctx = ssl.create_default_context()
        ctx.check_hostname = False
        ctx.verify_mode = ssl.CERT_NONE
        # CookieJar нужен: камера ставит сессионную cookie, и последующие запросы
        # должны её отправлять (иначе no_login). Дополнительно храним cookie и токен
        # в памяти или файле.
        self.cookies = CookieJar()
        self.opener = build_opener(HTTPSHandler(context=ctx),
                                   HTTPCookieProcessor(self.cookies))
        if in_memory_session is not None:
            self.token = in_memory_session.get("token") or None
            self.session_cookie = in_memory_session.get("cookie") or None
        elif session_path and os.path.exists(session_path):
            try:
                with open(session_path, encoding="utf-8") as fh:
                    sess = json.load(fh)
                self.token = sess.get("token") or None
                self.session_cookie = sess.get("cookie") or None
            except (OSError, ValueError):
                pass

    def save_session(self) -> None:
        if self.in_memory_session is not None:
            self.in_memory_session["token"] = self.token
            self.in_memory_session["cookie"] = self.session_cookie
            return
        if not self.session_path:
            return
        data = {"token": self.token, "cookie": self.session_cookie}
        try:
            with open(self.session_path, "w", encoding="utf-8") as fh:
                json.dump(data, fh)
        except OSError:
            pass

    def ensure_auth(self, user: str, password: str) -> bool:
        """Использует сохранённую сессию, если она рабочая; иначе логинится (1 раз)."""
        if self.token:
            res = self.plate_groups()
            if res.status == 200 and "error_code" not in res.json():
                if self.debug:
                    print("[debug] сессия из кэша рабочая, логин не требуется")
                return True
        res = self.login(user, password)
        return res.status == 200

    # ---------- низкоуровневый HTTP ----------
    def _send(self, url: str, body: bytes, headers: dict) -> HttpResult:
        req = Request(url, data=body, headers=headers, method="POST")
        try:
            with self.opener.open(req, timeout=self.timeout) as resp:
                raw = resp.read(4_000_000)
                if "gzip" in resp.headers.get("Content-Encoding", "").lower():
                    try:
                        raw = gzip.decompress(raw)
                    except Exception:  # noqa: BLE001
                        pass
                return HttpResult(resp.status, dict(resp.headers), raw)
        except HTTPError as err:
            raw = b""
            try:
                raw = err.read()
            except Exception:  # noqa: BLE001
                pass
            return HttpResult(err.code, dict(err.headers or {}), raw)
        except (URLError, ssl.SSLError, ConnectionError, TimeoutError) as err:  # noqa: BLE001
            return HttpResult(None, {}, str(err).encode("utf-8"))

    def post(self, path: str, data: dict | None,
             user: str | None = None, password: str | None = None,
             extra: dict | None = None, raw_body: bytes | None = None) -> HttpResult:
        """POST /API/<path>. При заданном user/password — с Digest-аутентификацией."""
        url = f"{self.base}/API/{path}"
        uri = f"/API/{path}"
        if raw_body is None:
            payload: dict = {"version": API_VERSION, "data": data if data is not None else {}}
            if extra:
                payload.update(extra)
            body = json.dumps(payload).encode("utf-8")
        else:
            body = raw_body

        base_headers = {"Content-Type": "application/json", "Accept": "application/json"}
        if self.token:
            base_headers["X-csrftoken"] = self.token
        if self.session_cookie:
            base_headers["Cookie"] = self.session_cookie

        result = self._send(url, body, dict(base_headers))

        # Требуется Digest-аутентификация.
        if result.status == 401 and user is not None:
            www = result.headers.get("www-authenticate", "")
            scheme, params = parse_www_authenticate(www)
            if scheme.lower() == "digest" and params:
                auth = build_digest_header("POST", uri, user, password or "", params,
                                           self.userhash_mode)
                headers = dict(base_headers)
                headers["Authorization"] = auth
                if self.debug:
                    print(f"[debug] challenge: {params}")
                    print(f"[debug] Authorization: {auth}")
                result = self._send(url, body, headers)

        return result

    # ---------- авторизация ----------
    def login_range(self) -> HttpResult:
        return self.post("Login/Range", {})

    def login(self, user: str, password: str) -> HttpResult:
        result = self.post("Web/Login", {}, user=user, password=password)
        # токен — в заголовке X-csrftoken (до первой запятой)
        tok = result.headers.get("x-csrftoken")
        if tok:
            self.token = tok.split(",")[0].strip()
        # сессионная cookie — из Set-Cookie
        sc = result.headers.get("set-cookie")
        if sc:
            self.session_cookie = sc.split(";")[0].strip()
        if self.debug:
            print(f"[debug] login headers: {result.headers}")
            print(f"[debug] cookies: {[c.name for c in self.cookies]}")
        if result.status == 200:
            self.save_session()
        return result

    def logout(self) -> HttpResult:
        result = self.post("Web/Logout", {})
        self.token = None
        self.session_cookie = None
        if self.in_memory_session is not None:
            self.in_memory_session["token"] = None
            self.in_memory_session["cookie"] = None
        elif self.session_path and os.path.exists(self.session_path):
            try:
                os.remove(self.session_path)
            except OSError:
                pass
        return result

    def auth_probe(self) -> HttpResult:
        """Неаутентифицированный запрос логина — чтобы увидеть WWW-Authenticate."""
        return self.post("Web/Login", {})

    # ---------- номера ----------
    # Внимание: списки номеров/лиц обслуживаются транспортом /API/AI/<msgType>,
    # а не /API/<endpoint> (по реверсу: url="/API/AI/"+msgType).
    def ai(self, msg_type: str, data: dict) -> HttpResult:
        return self.post("AI/" + msg_type, data, extra={"msgType": msg_type})

    def plate_groups(self) -> HttpResult:
        return self.ai("PlateGroup/Get",
                       {"MsgId": "", "DefaultVal": 0, "SimpleInfo": 0, "GroupsId": []})

    def plates_count(self) -> HttpResult:
        return self.ai("AddedPlates/GetCount", {})

    def plates_get_id(self, grp_ids: list | None = None) -> HttpResult:
        return self.ai("AddedPlates/GetId",
                       {"MsgId": "", "PlateInfo": [], "GrpId": grp_ids or []})

    def plates_get_by_id(self, plate_ids: list) -> HttpResult:
        return self.ai("AddedPlates/GetById", {"MsgId": "", "PlatesId": plate_ids})

    def plates_add(self, plate_infos: list) -> HttpResult:
        return self.ai("Plates/Add", {"MsgId": "", "PlateInfo": plate_infos})

    def plates_modify(self, plate_infos: list) -> HttpResult:
        return self.ai("Plates/Modify", {"MsgId": "", "PlateInfo": plate_infos})

    def plates_remove(self, plate_infos: list) -> HttpResult:
        return self.ai("Plates/Remove", {"MsgId": "", "PlateInfo": plate_infos})

    def plates_get_by_id(self, plate_ids: list) -> HttpResult:
        return self.ai("AddedPlates/GetById", {"MsgId": "", "PlatesId": plate_ids})

    def inspect(self) -> dict:
        """Чтение нескольких сущностей за один сеанс (экономит лимит логинов)."""
        out: dict = {}
        out["AI/PlateGroup/Get"] = self.plate_groups().json()
        out["AI/AddedPlates/GetCount"] = self.plates_count().json()
        out["AI/AddedPlates/GetId"] = self.plates_get_id().json()
        return out


def dump(result: HttpResult) -> None:
    print(f"HTTP {result.status}")
    if "www-authenticate" in result.headers:
        print(f"WWW-Authenticate: {result.headers['www-authenticate']}")
    if "x-csrftoken" in result.headers:
        print(f"X-csrftoken: {result.headers['x-csrftoken']}")
    print(json.dumps(result.json(), ensure_ascii=False, indent=2))


def main() -> None:
    setup_console()
    parser = argparse.ArgumentParser(description="Клиент REST API камеры Redline.")
    parser.add_argument("host")
    parser.add_argument("command", choices=[
        "range", "auth-probe", "login", "logout", "call", "send",
        "plates-groups", "plates-count", "plates-id", "plates-by-id",
        "plates-add", "plates-remove", "inspect", "ai",
        "read-all", "plate-add", "plate-del", "plate-mod",
    ])
    parser.add_argument("--port", type=int, default=None)
    parser.add_argument("--https", action="store_true")
    parser.add_argument("--timeout", type=float, default=10.0)
    parser.add_argument("-U", "--user", default=None)
    parser.add_argument("-P", "--password", default=None)
    parser.add_argument("--path", default="Login/Range", help="Для команды call")
    parser.add_argument("--data", default="{}", help="JSON тела для call/send/plates-*")
    parser.add_argument("--msg-type", default=None, help="msgType для send")
    # Камера заявляет userhash=true, но фактически ожидает обычное имя (проверено).
    parser.add_argument("--userhash", choices=["auto", "on", "off"], default="off",
                        help="Режим userhash для Digest (по умолчанию off — так работает камера).")
    parser.add_argument("--num", default="", help="Госномер для plate-add/plate-del/plate-mod.")
    parser.add_argument("--group", type=int, default=1,
                        help="Id группы номеров (1 = Allow List) для read-all/plate-*.")
    parser.add_argument("--color", type=int, default=None,
                        help="Цвет номера (PlateColor): 0=Синий,1=Зелёный,2=Жёлтый,"
                             "3=Чёрный,4=Белый,5=Прочее.")
    parser.add_argument("--debug", action="store_true", help="Печать Authorization и challenge.")
    here = os.path.dirname(os.path.abspath(__file__))
    default_session = os.environ.get("SESSION_FILE") or os.path.abspath(os.path.join(here, "..", ".session_cookie"))
    parser.add_argument("--session", default=default_session,
                        help="Файл сессии (cookie+token); повторные запуски не логинятся заново.")
    args = parser.parse_args()

    port = args.port if args.port is not None else (443 if args.https else 80)
    client = RedlineClient(args.host, port, args.https, args.timeout,
                           userhash_mode=args.userhash, debug=args.debug,
                           session_path=args.session)

    if args.command == "range":
        dump(client.login_range())
        return
    if args.command == "auth-probe":
        dump(client.auth_probe())
        return
    if args.command == "logout":
        dump(client.logout())
        return
    if args.command == "call":
        dump(client.post(args.path, json.loads(args.data),
                         user=args.user, password=args.password))
        return
    if args.command == "send":
        dump(client.post(args.msg_type or args.path, json.loads(args.data),
                         user=args.user, password=args.password,
                         extra={"msgType": args.msg_type or args.path}))
        return
    if args.command == "ai":
        # вызов AI-транспорта: POST /API/AI/<path> с msgType=<path>
        if args.user:
            res = client.login(args.user, args.password or "")
            if res.status != 200:
                print(f"Логин не удался (HTTP {res.status}):")
                dump(res)
                sys.exit(1)
        dump(client.ai(args.path, json.loads(args.data)))
        return

    # логин требуется для команд с номерами
    if args.user:
        res = client.login(args.user, args.password or "")
        if res.status != 200:
            print(f"Логин не удался (HTTP {res.status}):")
            dump(res)
            sys.exit(1)
        print(f"[login ok, token={client.token}]")

    if args.command == "login":
        print("[login ok]")
    elif args.command == "inspect":
        data = client.inspect()
        for key, val in data.items():
            print("=" * 60)
            print(f"# {key}")
            print(json.dumps(val, ensure_ascii=False, indent=2))
    elif args.command == "plates-groups":
        dump(client.plate_groups())
    elif args.command == "plates-count":
        dump(client.plates_count())
    elif args.command == "plates-id":
        dump(client.plates_get_id([args.group]))
    elif args.command == "plates-by-id":
        dump(client.plates_get_by_id(json.loads(args.data)))
    elif args.command == "read-all":
        # ПОЛНАЯ выгрузка списка номеров группы (решает проблему пагинации).
        res = client.plates_get_id([args.group]).json()
        nums = res.get("data", {}).get("PlatesId", [])
        print(f"Группа {args.group}: всего номеров = {len(nums)}")
        print(json.dumps(nums, ensure_ascii=False, indent=2))
    elif args.command == "plate-add":
        info = {"Id": args.num, "GrpId": args.group, "PlateColor": 0, "Sex": 0,
                "CarBrand": "", "CarType": "", "Owner": "", "IdCode": "",
                "Job": "", "Phone": "", "Domicile": "", "Remark": ""}
        dump(client.plates_add([info]))
    elif args.command == "plate-del":
        dump(client.plates_remove([{"Id": args.num, "GrpId": args.group}]))
    elif args.command == "plate-mod":
        # read-modify-write: сначала читаем текущую запись, чтобы НЕ затереть
        # ФИО/телефон/адрес, затем меняем только указанные поля.
        cur = client.plates_get_by_id([args.num]).json().get("data", {}).get("PlateInfo", [])
        info = cur[0] if cur else {"Id": args.num, "GrpId": args.group}
        if args.color is not None:
            info["PlateColor"] = args.color
        dump(client.plates_modify([info]))
    elif args.command == "plates-add":
        dump(client.plates_add(json.loads(args.data)))
    elif args.command == "plates-remove":
        dump(client.plates_remove(json.loads(args.data)))


if __name__ == "__main__":
    main()
