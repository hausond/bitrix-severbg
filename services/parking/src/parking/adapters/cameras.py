"""
cameras.py — список камер и проверка их доступности (пинг + HTTP API).

Проверка использует stdlib: сокеты для ping (TCP), urllib для API.
Никаких ПДн не выводится: читаются только госномера (для счётчика).
"""

from __future__ import annotations

import os
import re
import socket
import ssl
import subprocess
import sys
import time
from urllib.error import HTTPError, URLError
from urllib.request import Request, build_opener, HTTPSHandler

from parking.domain.registry import CAMERAS

API_VERSION = "0.8.0"


def load_env_file() -> str:
    """Подхватывает переменные из .env (если файла нет — тихо).

    Формат: `KEY=VALUE` по строке, `#` — комментарий. Уже заданные в системе
    переменные НЕ перезаписываются. Благодаря этому пароль камер и вебхук
    Битрикса не нужно вводить вручную при каждом запуске. Вызывается при загрузке настроек
    (parking.config.load_settings), а не при импорте модуля.
    """
    candidates = []
    if env_from_var := os.environ.get("ENV_FILE", "").strip():
        candidates.append(env_from_var)
    # Корень сервиса (services/parking) при запуске из рабочей копии; в образе .env нет — окружение
    # задаёт compose.
    service_root = os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", ".."))
    candidates.extend([
        os.path.join(os.getcwd(), ".env"),
        os.path.join(service_root, ".env"),
    ])
    for path in candidates:
        if not path or not os.path.isfile(path):
            continue
        try:
            with open(path, encoding="utf-8-sig") as fh:
                for line in fh:
                    line = line.strip()
                    if not line or line.startswith("#") or "=" not in line:
                        continue
                    key, _, val = line.partition("=")
                    key, val = key.strip(), val.strip().strip('"').strip("'")
                    if key and key not in os.environ:
                        os.environ[key] = val
            return path
        except OSError:
            pass
    return ""



def _setup_console() -> None:
    for stream in (sys.stdout, sys.stderr):
        try:
            stream.reconfigure(encoding="utf-8")  # type: ignore[attr-defined]
        except Exception:
            pass


def ping_tcp(host: str, port: int = 80, timeout: float = 1.0) -> tuple[bool, float | None]:
    """Проверка доступности: TCP-connect (быстро, без прав root)."""
    t0 = time.perf_counter()
    try:
        with socket.create_connection((host, port), timeout=timeout):
            return True, round((time.perf_counter() - t0) * 1000, 1)
    except OSError:
        return False, None


def ping_icmp(host: str) -> tuple[bool, float | None]:
    """ICMP-пинг через системный ping (кроссплатформенно: Windows и Linux). Возвращает (успех, мс)."""
    try:
        if sys.platform == "win32":
            cmd = ["ping", "-n", "1", "-w", "1000", host]
        else:
            # Linux / Unix / Docker
            cmd = ["ping", "-c", "1", "-W", "1", host]

        out = subprocess.run(
            cmd,
            capture_output=True, text=True, timeout=5,
        )
        stdout_lower = out.stdout.lower()
        if "ttl" in stdout_lower:
            if "<1ms" in stdout_lower or "<1 ms" in stdout_lower or "<1мс" in stdout_lower:
                return True, 0.5
            m = re.search(r"(?:time|время)[=<]\s*([\d\.]+)\s*(?:ms|мс)?", out.stdout, re.IGNORECASE)
            ms = float(m.group(1)) if m else None
            return True, ms
        return False, None
    except Exception:
        return False, None


def _opener():
    ctx = ssl.create_default_context()
    ctx.check_hostname = False
    ctx.verify_mode = ssl.CERT_NONE
    return build_opener(HTTPSHandler(context=ctx))


def api_range(host: str, port: int = 80, timeout: float = 5.0) -> tuple[bool, str, str]:
    """GET-эквивалент: POST /API/Login/Range. Возвращает (ok, version, error)."""
    url = f"http://{host}:{port}/API/Login/Range"
    body = f'{{"version":"{API_VERSION}","data":{{}}}}'.encode("utf-8")
    req = Request(url, data=body, headers={"Content-Type": "application/json"}, method="POST")
    try:
        with _opener().open(req, timeout=timeout) as resp:
            raw = resp.read(65536).decode("utf-8", errors="replace")
        m = re.search(r'"site_version"\s*:\s*"([^"]+)"', raw)
        return True, (m.group(1) if m else ""), ""
    except (HTTPError, URLError, OSError, TimeoutError) as exc:
        return False, "", str(exc)


def _resolve_cam_id(host: str) -> str:
    """Определяет camera_id по IP-адресу камеры."""
    for c in CAMERAS:
        if c.get("host") == host:
            return c.get("id", "")
    return ""


def api_plates(host: str, port: int, group: int, user: str, password: str,
               timeout: float = 8.0, session_path: str = "",
               camera_id: str | None = None) -> tuple[list[str] | None, str]:
    """Логин (Digest) + AddedPlates/GetId → список госномеров. Без ПДн (только номера)."""
    from parking.adapters.redline_gateway import is_gateway_mode, gateway_api_plates

    if is_gateway_mode():
        cid = camera_id or _resolve_cam_id(host)
        if not cid:
            return None, f"не удалось сопоставить host {host} с camera_id"
        return gateway_api_plates(cid, group)

    try:
        from parking.adapters.redline_api import RedlineClient
        from parking.adapters.redline_manager import get_redline_manager
        mgr = get_redline_manager()
    except Exception as exc:  # noqa: BLE001
        return None, f"менеджер сессий недоступен: {exc}"

    in_cool, rem = mgr.is_in_cooldown(host)
    if in_cool:
        return None, f"камера в защитном кулдауне ({rem} с) во избежание бана IP"

    with mgr.lock_for(host):
        in_cool, rem = mgr.is_in_cooldown(host)
        if in_cool:
            return None, f"камера в защитном кулдауне ({rem} с) во избежание бана IP"

        sess_data = mgr.get_session_data(host)
        cli = RedlineClient(host, port, False, timeout, userhash_mode="off",
                            session_path=session_path or None,
                            in_memory_session=sess_data)
        if user:
            if not cli.ensure_auth(user, password):
                mgr.record_auth_failure(host, "ensure_auth failed")
                return None, "логин не удался (возможен блок ~180 c)"
        elif not cli.token:
            return None, "нет учётных данных"

        data = cli.plates_get_id([group]).json().get("data", {})
        if "PlatesId" not in data:
            if user and cli.login(user, password).status == 200:
                data = cli.plates_get_id([group]).json().get("data", {})
            if "PlatesId" not in data:
                mgr.record_auth_failure(host, "PlatesId missing")
                return None, "не удалось прочитать список"

        mgr.record_auth_success(host, cli.token, cli.session_cookie)
        plates_raw = data.get("PlatesId", [])
        return [str(p).strip() for p in plates_raw if str(p).strip()], ""


def api_plate_groups(host: str, port: int, user: str, password: str,
                     timeout: float = 8.0, camera_id: str | None = None) -> tuple[list[dict], str]:
    """Читает группы номеров (PlateGroup/Get): политика, включённость, схожесть, расписание.

    Это «конфигурация доступа» камеры (что разрешено/запрещено, сколько номеров в группе).
    В режиме шлюза недоступно — возвращаем пусто.
    """
    # Группы номеров читаем напрямую с камеры (шлюз redline-gateway их не отдаёт).
    try:
        from parking.adapters.redline_api import RedlineClient
        from parking.adapters.redline_manager import get_redline_manager
        mgr = get_redline_manager()
    except Exception as exc:  # noqa: BLE001
        return [], f"менеджер сессий недоступен: {exc}"
    in_cool, rem = mgr.is_in_cooldown(host)
    if in_cool:
        return [], f"камера в защитном кулдауне ({rem} с)"
    with mgr.lock_for(host):
        in_cool, rem = mgr.is_in_cooldown(host)
        if in_cool:
            return [], f"камера в защитном кулдауне ({rem} с)"
        sess = mgr.get_session_data(host)
        cli = RedlineClient(host, port, False, timeout, userhash_mode="off",
                            session_path=None, in_memory_session=sess)
        if user and cli.login(user, password).status != 200:
            mgr.record_auth_failure(host, "login failed")
            return [], "логин не удался"
        data = cli.plate_groups().json().get("data", {})
        if not data.get("Group"):
            # Пустой ответ сразу после входа — повтор.
            data = cli.plate_groups().json().get("data", {})
        mgr.record_auth_success(host, cli.token, cli.session_cookie)
        return data.get("Group", []) or [], ""


# Человекочитаемые цвета (как в интерфейсе камеры).
COLOR_NAMES = {0: "Синий", 1: "Зелёный", 2: "Жёлтый", 3: "Чёрный", 4: "Белый", 5: "Прочее"}


def api_plates_details(host: str, port: int, group: int, ids: list[str], user: str,
                       password: str, timeout: float = 10.0,
                       session_path: str = "", chunk: int = 100,
                       camera_id: str | None = None) -> tuple[list[dict] | None, str]:
    """Читает детали номеров пачками (AddedPlates/GetById).

    Возвращает список записей с полями Id, PlateColor, Owner, Phone (для таблицы).
    Персональные данные (ФИО/телефон) — по требованию заказчика показываем.
    """
    from parking.adapters.redline_gateway import is_gateway_mode, gateway_api_plates_details

    if is_gateway_mode():
        cid = camera_id or _resolve_cam_id(host)
        if not cid:
            return None, f"не удалось сопоставить host {host} с camera_id"
        return gateway_api_plates_details(cid, group, ids)

    try:
        from parking.adapters.redline_api import RedlineClient
        from parking.adapters.redline_manager import get_redline_manager
        mgr = get_redline_manager()
    except Exception as exc:  # noqa: BLE001
        return None, f"менеджер сессий недоступен: {exc}"

    in_cool, rem = mgr.is_in_cooldown(host)
    if in_cool:
        return None, f"камера в защитном кулдауне ({rem} с) во избежание бана IP"

    with mgr.lock_for(host):
        in_cool, rem = mgr.is_in_cooldown(host)
        if in_cool:
            return None, f"камера в защитном кулдауне ({rem} с) во избежание бана IP"

        sess_data = mgr.get_session_data(host)
        cli = RedlineClient(host, port, False, timeout, userhash_mode="off",
                            session_path=session_path or None,
                            in_memory_session=sess_data)
        if user and not cli.ensure_auth(user, password):
            mgr.record_auth_failure(host, "ensure_auth failed")
            return None, "логин не удался"

        out: list[dict] = []
        for i in range(0, len(ids), chunk):
            part = ids[i:i + chunk]
            data = cli.plates_get_by_id(part).json().get("data", {})
            for p in data.get("PlateInfo", []):
                out.append({
                    "Id": p.get("Id", ""),
                    "Owner": p.get("Owner", ""),
                    "Phone": p.get("Phone", ""),
                    "PlateColor": p.get("PlateColor", 0),
                    "Color": COLOR_NAMES.get(p.get("PlateColor", 0), "—"),
                    "GrpId": p.get("GrpId", group),
                    "CarType": p.get("CarType", ""),
                    "CarBrand": p.get("CarBrand", ""),
                    "Remark": p.get("Remark", ""),
                })
        mgr.record_auth_success(host, cli.token, cli.session_cookie)
        return out, ""


def check_camera(cam: dict, with_plates: bool = False) -> dict:
    """Полная проверка одной камеры. Возвращает словарь-результат."""
    from parking.adapters.redline_gateway import (
        is_gateway_mode,
        gateway_get_camera_status,
        gateway_api_plates,
    )

    cid = cam.get("id") or _resolve_cam_id(cam.get("host", ""))
    host = cam["host"]
    port = cam.get("port", 80)

    if is_gateway_mode():
        gw = gateway_get_camera_status(cid) if cid else {}
        tcp_ok = bool(gw.get("tcp_ok", gw.get("is_online", False)))
        tcp_ms = gw.get("tcp_ms")
        http_ok = bool(gw.get("http_ok", gw.get("is_online", False)))
        version = str(gw.get("site_version", ""))
        err = str(gw.get("error", ""))
        if not gw:
            err = "шлюз redline-gateway не вернул статус камеры"
        plates: list[str] | None = None
        if with_plates and http_ok and cid:
            plates, perr = gateway_api_plates(cid, cam.get("group", 1))
            if perr and not err:
                err = perr
        return {
            "camera_id": cid, "name": cam["name"], "park": cam["park"], "host": host,
            "icmp_ok": tcp_ok, "icmp_ms": tcp_ms,
            "tcp_ok": tcp_ok, "tcp_ms": tcp_ms,
            "http_ok": http_ok, "site_version": version,
            "plates_count": (len(plates) if plates is not None else None),
            "plates": plates,
            "error": err,
        }

    icmp_ok, icmp_ms = ping_icmp(host)
    tcp_ok, tcp_ms = ping_tcp(host, port)
    http_ok, version, err = api_range(host, port)

    plates: list[str] | None = None
    if with_plates and http_ok:
        user, pwd, _ = camera_creds(cam)
        plates, perr = api_plates(
            host, port, cam.get("group", 1), user, pwd, camera_id=cam.get("id")
        )
        if perr and not err:
            err = perr

    return {
        "camera_id": cam["id"], "name": cam["name"], "park": cam["park"], "host": host,
        "icmp_ok": icmp_ok, "icmp_ms": icmp_ms,
        "tcp_ok": tcp_ok, "tcp_ms": tcp_ms,
        "http_ok": http_ok, "site_version": version,
        "plates_count": (len(plates) if plates is not None else None),
        "plates": plates,
        "error": err,
    }


def camera_creds(cam: dict) -> tuple[str, str, str]:
    """Учётные данные камеры: (user, password, session_file).
    session_file возвращается как пустая строка "" для использования
    in-memory сессий (RedlineSessionManager).
    """
    user = (os.environ.get(cam.get("user_env", ""), "") or
            os.environ.get("CAMERA_USER", "")).strip()
    pwd = (os.environ.get(cam.get("pass_env", cam.get("password_env", "")), "") or
           os.environ.get("CAMERA_PASSWORD", "")).strip()
    return user, pwd, ""


if __name__ == "__main__":
    _setup_console()
    import json as _json
    with_plates = "--plates" in sys.argv
    for cam in CAMERAS:
        print(_json.dumps(check_camera(cam, with_plates), ensure_ascii=False, indent=2))
