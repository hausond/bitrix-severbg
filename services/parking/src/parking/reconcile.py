"""
reconcile.py — обратная сверка: что ДОЛЖНО быть в камере (по заявкам) ↔ что реально есть.

Логика (docs/plans/reconciliation-plan.md): сравниваем номера в камере с заявками
воронки 1 за скользящее окно (последние N дней). Эталон — заявки, доведённые до
`C1:WON`: `add` добавляет номер, `remove` исключает, `change` меняет старый на новый.
Заявки не в `C1:WON`, а также текст вместо номера — на эталон не влияют.

Расхождения:
  * `missing`      — номер есть в заявке (эталон), но в камере нет → жильца не пустят (критично);
  * `extra`        — номер есть в камере, окно про него «знает» (добавляли/удаляли), но в
                     эталоне его быть не должно → вероятно, не удалили;
  * `stale_owner`  — номер есть, но ФИО/телефон в камере не совпадают с контактом заявки;
  * `color`        — цвет номера в камере не «Прочее» (5).

Старые номера (заведённые до окна, о которых в окне ничего нет) намеренно НЕ считаются
расхождениями — их много и они «висят» по решению. Панель только ПОКАЗЫВАЕТ расхождения
и ничего в камерах не меняет (теневой режим).

Ядро (`reference_from_deals`, `compare`) — чистые функции без I/O: 100% юнит-тесты.
Чтение Битрикса и снимок камер вынесены в `read_window_deals` и вызываются сервисом.
"""

from __future__ import annotations

import re
import time
from typing import Any

from parking.domain.rules import (
    CATEGORY,
    WON_STAGE,
    F,
    parse_deal,
)

# Окно сверки по умолчанию (дней) и предел допустимого значения.
WINDOW_DEFAULT_DAYS = 30
WINDOW_MIN_DAYS = 1
WINDOW_MAX_DAYS = 365

# Цвет «Прочее» — его ставит и автодобавление, и ручные операции; любой другой у эталона — расхождение.
COLOR_OTHER = 5

# Поля сделки для чтения окна: стандартные + поля заявки (номера/место/паркинг).
RECON_SELECT = ["id", "stageId", "createdTime", "categoryId", *F.values()]


def clamp_days(days: Any) -> int:
    """Приводит окно в днях к допустимому диапазону (некорректное — к значению по умолчанию)."""
    try:
        n = int(days)
    except (TypeError, ValueError):
        return WINDOW_DEFAULT_DAYS
    return max(WINDOW_MIN_DAYS, min(WINDOW_MAX_DAYS, n))


def _norm(s: Any) -> str:
    return " ".join(str(s or "").split()).lower()


def _digits(s: Any) -> str:
    return re.sub(r"\D", "", str(s or ""))


def _owner_matches(cam_owner: Any, place: Any, fio: Any) -> bool:
    """Совпадает ли владелец в камере с «место + ФИО» заявки.

    Пустое ожидание или пустая камера — расхождением не считаем (нечего сверять).
    Сравниваем без учёта регистра и лишних пробелов; допускаем, что в камере записан
    только ФИО без места.
    """
    cam = _norm(cam_owner)
    if not cam:
        return True
    expected = _norm(f"{place or ''} {fio or ''}")
    if not expected:
        return True
    if cam == expected:
        return True
    fio_n = _norm(fio)
    return bool(fio_n) and fio_n in cam


def _phone_matches(cam_phone: Any, phone: Any) -> bool:
    """Совпадают ли телефоны по последним 10 цифрам (формат записи бывает разным)."""
    cam = _digits(cam_phone)
    exp = _digits(phone)
    if not cam or not exp:
        return True
    return cam[-10:] == exp[-10:]


def reference_from_deals(
    deals: list[dict[str, Any]], *, days: int = WINDOW_DEFAULT_DAYS, now: int | None = None
) -> dict[str, dict[str, Any]]:
    """Строит эталон по камерам из заявок окна (чистая функция).

    Принимает разобранные заявки (как `parse_deal`: op/adds/dels/camera_id/place/fio/phone/
    created_at/stage_id). Учитываются только заявки в `C1:WON` и не старше окна; порядок
    применения — по дате подачи (сначала старые), чтобы `add` и последующий `remove`
    взаимно сокращались.

    Возвращает {camera_id: {"plates": {номер: {deal_id, place, fio, phone}}, "touched": {номера}}}.
      * `plates` — итоговый эталон: что должно быть в камере;
      * `touched` — все номера, о которых окно «знает» (добавляли/меняли/удаляли) —
        нужно для поиска `extra`.
    """
    cutoff = int(now if now is not None else time.time()) - days * 86400
    ref: dict[str, dict[str, Any]] = {}

    ordered = sorted(deals, key=lambda d: int(d.get("created_at") or 0))
    for d in ordered:
        if d.get("stage_id") != WON_STAGE:
            continue
        created = int(d.get("created_at") or 0)
        if created and created < cutoff:
            continue
        cam_id = d.get("camera_id") or ""
        if not cam_id:
            continue
        bucket = ref.setdefault(cam_id, {"plates": {}, "touched": set()})
        meta = {
            "deal_id": d.get("deal_id"),
            "place": d.get("place", ""),
            "fio": d.get("fio", ""),
            "phone": d.get("phone", ""),
        }
        for plate in d.get("adds", []):
            bucket["plates"][plate] = dict(meta)
            bucket["touched"].add(plate)
        for plate in d.get("dels", []):
            bucket["plates"].pop(plate, None)
            bucket["touched"].add(plate)
    return ref


def compare(
    reference: dict[str, dict[str, Any]],
    cameras: dict[str, dict[str, dict[str, Any]]],
) -> list[dict[str, Any]]:
    """Сравнивает эталон со снимками камер (чистая функция).

    `cameras` — {camera_id: {номер: {"owner", "phone", "color"}}}.
    Возвращает список расхождений (отсортирован по камере, типу и номеру).
    """
    findings: list[dict[str, Any]] = []

    for cam_id in sorted(reference):
        ref = reference[cam_id]
        plates = ref.get("plates", {})
        touched = ref.get("touched", set())
        cam = cameras.get(cam_id) or {}
        cam_plates = set(cam)

        for plate in sorted(plates):
            meta = plates[plate]
            if plate not in cam_plates:
                findings.append(
                    {
                        "kind": "missing",
                        "camera_id": cam_id,
                        "plate": plate,
                        "deal_id": meta.get("deal_id"),
                        "place": meta.get("place", ""),
                        "detail": "в заявке есть, в камере нет",
                    }
                )
                continue
            info = cam[plate]
            if not _owner_matches(info.get("owner"), meta.get("place"), meta.get("fio")) or not _phone_matches(
                info.get("phone"), meta.get("phone")
            ):
                findings.append(
                    {
                        "kind": "stale_owner",
                        "camera_id": cam_id,
                        "plate": plate,
                        "deal_id": meta.get("deal_id"),
                        "place": meta.get("place", ""),
                        "detail": "ФИО/телефон в камере не совпадают с заявкой",
                    }
                )
            if int(info.get("color", COLOR_OTHER)) != COLOR_OTHER:
                findings.append(
                    {
                        "kind": "color",
                        "camera_id": cam_id,
                        "plate": plate,
                        "deal_id": meta.get("deal_id"),
                        "place": meta.get("place", ""),
                        "detail": "цвет номера не «Прочее»",
                    }
                )

        # extra: камера «знает» номер (окно его добавляло/удаляло), но в эталоне его быть не должно.
        for plate in sorted((cam_plates & set(touched)) - set(plates)):
            findings.append(
                {
                    "kind": "extra",
                    "camera_id": cam_id,
                    "plate": plate,
                    "deal_id": None,
                    "place": "",
                    "detail": "в камере есть, в свежих заявках нет",
                }
            )

    return findings


def counts(findings: list[dict[str, Any]]) -> dict[str, int]:
    """Сводка по типам расхождений (нулевые типы — тоже в ответе)."""
    out = {"missing": 0, "extra": 0, "stale_owner": 0, "color": 0}
    for f in findings:
        out[f["kind"]] = out.get(f["kind"], 0) + 1
    return out


def read_window_deals(cli: Any, store: Any, days: int, now: int | None = None) -> list[dict[str, Any]]:
    """Читает заявки воронки 1 из Битрикса и возвращает разобранные заявки окна (I/O).

    ФИО/телефон контакта берутся из кэша (сутки) или из Битрикса — как в движке
    автодобавления. Заявки вне окна и не в `C1:WON` отбрасываются.
    """
    cutoff = int(now if now is not None else time.time()) - days * 86400
    items = cli.category_deals(CATEGORY, RECON_SELECT)
    out: list[dict[str, Any]] = []
    for it in items:
        p = parse_deal(it)
        created = int(p.get("created_at") or 0)
        if created and created < cutoff:
            continue
        if p.get("stage_id") != WON_STAGE:
            continue
        p["fio"], p["phone"] = _contact(cli, store, p.get("contact_id"))
        out.append(p)
    return out


def _contact(cli: Any, store: Any, contact_id: Any) -> tuple[str, str]:
    """ФИО и телефон контакта: из кэша (сутки) или из Битрикса. Ошибка — пустые строки."""
    if not contact_id:
        return "", ""
    cached = store.get_contact_cache(int(contact_id))
    if cached is not None:
        return cached["fio"], cached["phone"]
    try:
        info = cli.contact_info(int(contact_id))
    except Exception:
        return "", ""
    fio, phone = info.get("fio", ""), info.get("phone", "")
    store.set_contact_cache(int(contact_id), fio, phone)
    return fio, phone


def camera_snapshot(details: list[dict[str, Any]]) -> dict[str, dict[str, Any]]:
    """Снимок камеры из деталей (api_plates_details) → {номер: {owner, phone, color}}."""
    out: dict[str, dict[str, Any]] = {}
    for d in details:
        plate = str(d.get("Id") or "").strip()
        if not plate:
            continue
        out[plate] = {
            "owner": d.get("Owner", ""),
            "phone": d.get("Phone", ""),
            "color": int(d.get("PlateColor", COLOR_OTHER)),
        }
    return out
