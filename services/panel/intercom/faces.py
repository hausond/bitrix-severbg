#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
faces.py — база ЛИЦ домофонов Beward (DKS20211).

API (CGI /cgi-bin/facedb_cgi, Basic-авторизация):
  action=list&skip=N&count=M      — список лиц (TSV: id, type, name, gender,
                                    regtime, birthdate, idnumber, phone, address)
  action=upload                   — загрузка фото (multipart), затем add
  action=add&name=...&listtype=0&gender=0&birthdate=00-00-0000&...  — добавить
  action=remove&id=N              — удалить по id
  action=getface&id=N             — фото лица (JPEG)

ЧТЕНИЕ безопасно (list/getface). ЗАПИСЬ (add/remove) выполняется только по
явному действию из панели.
"""
from __future__ import annotations

import base64
import os
import re
import sys
import urllib.error
import urllib.parse
import urllib.request
from typing import Any

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from devices import all_devices, creds  # noqa: E402

FACE_CGI = "/cgi-bin/facedb_cgi"

# Колонки TSV списка лиц.
COLS = ["id", "listtype", "name", "gender", "regtime", "birthdate",
        "idnumber", "phone", "address"]


def _basic(user: str, pwd: str) -> str:
    return base64.b64encode(f"{user}:{pwd}".encode()).decode()


def _get(host: str, path: str, user: str, pwd: str,
         timeout: float = 15.0) -> tuple[int | None, bytes]:
    req = urllib.request.Request(f"http://{host}{path}", headers={
        "Authorization": "Basic " + _basic(user, pwd),
        "User-Agent": "parking-integration"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.status, r.read(4_000_000)
    except urllib.error.HTTPError as e:
        return e.code, e.read(50_000)
    except Exception:  # noqa: BLE001
        return None, b""


def list_faces(host: str, user: str, pwd: str, skip: int = 0,
               count: int = 200) -> list[dict[str, Any]]:
    """Список лиц панели (чтение)."""
    st, body = _get(host, f"{FACE_CGI}?action=list&skip={skip}&count={count}",
                    user, pwd)
    if st != 200:
        return []
    out: list[dict[str, Any]] = []
    for line in body.decode("utf-8", "replace").replace("\r", "\n").split("\n"):
        if not line.strip():
            continue
        parts = line.split("\t")
        if len(parts) < 9:
            continue
        out.append(dict(zip(COLS, [p.strip() for p in parts])))
    return out


def get_face_photo(host: str, user: str, pwd: str, face_id: str) -> bytes:
    """JPEG-фото лица по id (чтение)."""
    st, body = _get(host, f"{FACE_CGI}?action=getface&id={face_id}", user, pwd)
    return body if st == 200 else b""


def _post_multipart(host: str, path: str, user: str, pwd: str,
                    field: str, filename: str, data: bytes,
                    timeout: float = 30.0) -> tuple[int | None, str]:
    """POST multipart/form-data (для загрузки фото)."""
    boundary = "----parkingIntegrationBoundary"
    body = (
        f"--{boundary}\r\n"
        f'Content-Disposition: form-data; name="{field}"; filename="{filename}"\r\n'
        f"Content-Type: image/jpeg\r\n\r\n"
    ).encode() + data + f"\r\n--{boundary}--\r\n".encode()
    req = urllib.request.Request(f"http://{host}{path}", data=body, method="POST",
                                 headers={
        "Authorization": "Basic " + _basic(user, pwd),
        "Content-Type": f"multipart/form-data; boundary={boundary}",
        "User-Agent": "parking-integration"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.status, r.read(20_000).decode("utf-8", "replace")
    except urllib.error.HTTPError as e:
        return e.code, e.read(20_000).decode("utf-8", "replace")
    except Exception as exc:  # noqa: BLE001
        return None, str(exc)


def upload_photo(host: str, user: str, pwd: str, img: bytes,
                 filename: str = "face.jpg") -> tuple[int | None, str]:
    """Загружает фото лица на панель (action=upload). Возвращает (status, ответ).

    ВАЖНО: панель принимает ТОЛЬКО реальные JPEG-фото с лицом (синтетические
    или сильно сжатые изображения отклоняет с «Param error»).
    """
    st, body = _post_multipart(host, f"{FACE_CGI}?action=upload", user, pwd,
                               "filename", filename or "face.jpg", img)
    return st, body


def _load_photo(photo_path: str, photo_bytes: bytes) -> tuple[bytes, str, str]:
    """Возвращает (байты, имя файла, ошибка). Из файла или из переданных байтов."""
    if photo_bytes:
        return photo_bytes, "face.jpg", ""
    if photo_path:
        try:
            with open(photo_path, "rb") as fh:
                return fh.read(), os.path.basename(photo_path), ""
        except OSError as exc:
            return b"", "", f"фото не прочитано: {exc}"
    return b"", "", ""


def add_face(host: str, user: str, pwd: str, name: str, photo_path: str = "",
             gender: str = "0", listtype: str = "0", idnumber: str = "",
             phone: str = "", address: str = "",
             birthdate: str = "00-00-0000",
             photo_bytes: bytes = b"") -> dict:
    """Добавляет лицо. Сначала грузит фото (обязательно), затем action=add.

    ВНИМАНИЕ: изменяет базу лиц панели. Требуется реальное фото JPEG с лицом.
    """
    result: dict[str, Any] = {"ok": False, "host": host, "name": name, "steps": []}
    img, fname, err = _load_photo(photo_path, photo_bytes)
    if err:
        result["error"] = err
        return result
    if not img:
        result["error"] = "не задано фото (панель требует фото при добавлении)"
        return result
    if img[:2] != b"\xff\xd8":
        result["error"] = "файл не похож на JPEG (панель отклонит загрузку)"
        return result

    st, body = upload_photo(host, user, pwd, img, fname)
    result["steps"].append({"upload": st, "resp": body[:120]})
    if st != 200:
        result["error"] = (f"загрузка фото не удалась (HTTP {st}); "
                           "панель принимает только реальные JPEG с лицом")
        return result

    q = (f"{FACE_CGI}?action=add&listtype={listtype}&name={urllib.parse.quote(name)}"
         f"&gender={gender}&birthdate={birthdate}"
         f"&idnumber={urllib.parse.quote(idnumber)}&phone={urllib.parse.quote(phone)}"
         f"&address={urllib.parse.quote(address)}")
    st, body = _get(host, q, user, pwd, timeout=30.0)
    resp = body.decode("utf-8", "replace")
    result["steps"].append({"add": st, "resp": resp[:200]})
    result["response"] = resp
    if st == 200 and "id" in resp:
        m = re.search(r"id=(\d+)", resp)
        result["ok"] = True
        result["id"] = m.group(1) if m else ""
        result["total"] = (re.search(r"total=(\d+)", resp) or [None, ""])[1]
    else:
        result["error"] = f"добавление не удалось (HTTP {st})"
    return result


def edit_face(host: str, user: str, pwd: str, face_id: str, name: str,
              gender: str = "0", listtype: str = "0", idnumber: str = "",
              phone: str = "", address: str = "",
              birthdate: str = "00-00-0000",
              photo_bytes: bytes = b"") -> dict:
    """Меняет ФИО/данные лица по id (action=edit). Фото — опционально (newpic)."""
    q = (f"{FACE_CGI}?action=edit&id={face_id}&listtype={listtype}"
         f"&name={urllib.parse.quote(name)}&gender={gender}&birthdate={birthdate}"
         f"&idnumber={urllib.parse.quote(idnumber)}&phone={urllib.parse.quote(phone)}"
         f"&address={urllib.parse.quote(address)}")
    if photo_bytes:
        st, _ = upload_photo(host, user, pwd, photo_bytes)
        if st == 200:
            q += "&newpic=on"
    st, body = _get(host, q, user, pwd, timeout=30.0)
    return {"ok": st == 200, "host": host, "id": face_id, "status": st,
            "resp": body.decode("utf-8", "replace")[:160]}


def remove_face(host: str, user: str, pwd: str, face_id: str) -> dict:
    """Удаляет лицо по id. ВНИМАНИЕ: изменяет базу лиц панели."""
    st, body = _get(host, f"{FACE_CGI}?action=remove&id={face_id}", user, pwd)
    return {"ok": st == 200, "host": host, "id": face_id, "status": st,
            "resp": body.decode("utf-8", "replace")[:120]}


def list_all() -> list[dict]:
    """Лица со ВСЕХ панелей (чтение) — для поиска по ФИО."""
    out: list[dict] = []
    for d in all_devices():
        user, pwd = creds(d)
        for f in list_faces(d["host"], user, pwd):
            out.append({**f, "site": d["site"], "entrance": d["entrance"],
                        "host": d["host"], "device_id": d["id"]})
    return out


def search_by_name(query: str) -> list[dict]:
    """Поиск лиц по ФИО (подстрокой, без регистра) по всем панелям."""
    q = (query or "").strip().lower()
    if not q:
        return []
    return [f for f in list_all() if q in (f.get("name", "").lower())]


if __name__ == "__main__":
    for s in (sys.stdout, sys.stderr):
        try:
            s.reconfigure(encoding="utf-8")
        except Exception:
            pass
    if len(sys.argv) > 1 and sys.argv[1] == "list":
        host = sys.argv[2] if len(sys.argv) > 2 else "11.100.10.127"
        d = next((x for x in all_devices() if x["host"] == host), None)
        if not d:
            print(f"Панель {host} не найдена в справочнике.")
        else:
            user, pwd = creds(d)
            rows = list_faces(host, user, pwd)
            print(f"Лиц на {host}: {len(rows)}")
            for r in rows[:40]:
                print(f"  {r['id']:>4} {r['name'][:40]:42} {r['address']}")
    else:
        print("Использование: faces.py list [host]")
