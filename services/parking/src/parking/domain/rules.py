"""
rules.py — Чистая доменная бизнес-логика парковок (воронка 1).

Не содержит побочных эффектов (чистые функции):
  - Никаких сетевых вызовов (HTTP, Битрикс24, камеры Redline).
  - Никаких операций с базой данных SQLite.
  - Никаких потоков (threading) и глобальных мутаций.
  - 100% покрытие юнит-тестами.

Ответственность:
  1. Нормализация и валидация автомобильных госномеров РФ (кириллица→латиница).
  2. Разбор полей CRM-сделки Битрикс24 (одиночные/множественные, примечания).
  3. Сопоставление паркингов и камер.
  4. Определение типа операции (add, remove, change) и парная дельта номеров.
  5. Правила перехода между стадиями CRM (защита от повторного письма жильцу).
  6. Маскирование персональных данных (ПДн) для безопасного логирования.
"""

from __future__ import annotations

import datetime as dt
import re
from typing import Any

# Поля заявки воронки 1 («ПАРКИНГ-автооткрытие»).
F = {
    "add": "UF_CRM_DEAL_1710736559720",     # № автомобиля добавить
    "remove": "UF_CRM_DEAL_1710736531441",  # № автомобиля удалить
    "place": "UF_CRM_DEAL_1710429743457",   # № машино-места
    "park": "UF_CRM_DEAL_1710429800871",    # Адрес паркинга (значение списка)
    "egrn": "UF_CRM_1733717724563",         # ЕГРН на машино-место
}

CATEGORY = 1                     # ID воронки «ПАРКИНГ-автооткрытие»
NEW_STAGE = "C1:NEW"             # Новая заявка (в очереди на обработку)
WON_STAGE = "C1:WON"             # Исполнено (триггер автописьма жильцу в B24)
REVIEW_STAGE = "C1:UC_RDQTJD"    # Требуется ручная проверка оператором

# Стадии CRM, определяющие статус в панели управления:
DONE_STAGES = {"C1:WON"}                                # исполнено
FAIL_STAGES = {"C1:LOSE", "C1:UC_Z3EIMF"}              # не исполнено / возврат
REVIEW_STAGES = {"C1:UC_RDQTJD", "C1:UC_KA4QAU"}       # нужны документы / ручная проверка

# Соответствие идентификатора списка Битрикс24 «Адрес паркинга» читаемому адресу
PARK_ADDR = {
    "51": "г. Нефтеюганск, мкр. 17, строение 1",
    "53": "г. Нефтеюганск, сооружение 2/1",
    "55": "г. Нефтеюганск, мкр. 17, строение 11б",
}

# Соответствие идентификатора списка Битрикс24 камере Redline по умолчанию
PARK_CAMERA = {
    "51": "cam-mkr17-1",
    "53": "cam-soor2-1",
    "55": "cam-mkr17-11b",
}

# Шаблон российского госномера в нормализованном виде (латиница, верхний регистр):
# 1 буква + 3 цифры + 2 буквы + 2-3 цифры региона (например: P000OH186).
# Используются 12 букв, совпадающих по начертанию в кириллице и латинице:
# А, В, Е, К, М, Н, О, Р, С, Т, У, Х -> A, B, E, K, M, H, O, P, C, T, Y, X.
_PLATE_RE = re.compile(r"[ABEKMHOPCTYX]\d{3}[ABEKMHOPCTYX]{2}\d{2,3}")

# Разделители и знаки пунктуации (не считаются осмысленным примечанием)
_SEP_RE = re.compile(r"[\s,;:()/|\\.\-\u2013\u2014]+")

# Таблица транслитерации визуально совпадающих букв кириллицы в латиницу
_CYR_TO_LAT = {
    "А": "A", "В": "B", "Е": "E", "К": "K", "М": "M", "Н": "H",
    "О": "O", "Р": "P", "С": "C", "Т": "T", "У": "Y", "Х": "X",
}


def normalize_plate(s: str) -> str:
    """Нормализует строку госномера: верхний регистр, кириллица -> латиница,
    удаление пробелов и типовых разделителей."""
    if not s:
        return ""
    s_clean = s.upper().strip()
    out = []
    for ch in s_clean:
        if ch.isspace():
            continue
        out.append(_CYR_TO_LAT.get(ch, ch))
    return "".join(out)


def valid_plate(p: str) -> bool:
    """Проверяет, похожа ли нормализованная строка на валидный номер:
    длина 4-9 символов [0-9A-Z] и отсутствие серий из 3+ букв подряд.

    Отсекает случайные слова из примечаний (например 'MECTO' -> MECTO,
    'место 70' -> MECTO70). В стандартном российском госномере максимум
    2 буквы подряд.
    """
    if not p:
        return False
    if not re.fullmatch(r"[0-9A-Z]{4,9}", p):
        return False
    return not re.search(r"[A-Z]{3,}", p)


def field_list(item: dict, code: str) -> list[str]:
    """Извлекает непустые строковые значения поля заявки Битрикс24.

    Поле множественное (в CRM-форме жильцы нажимают «Добавить ещё»),
    поэтому значение может быть как списком, так и одиночным значением,
    содержащим один или несколько номеров через запятую.
    """
    if not isinstance(item, dict):
        return []
    v = item.get(code)
    if v in (None, "", [], {}):
        return []
    if isinstance(v, list):
        return [str(x).strip() for x in v if str(x).strip()]
    s = str(v).strip()
    return [s] if s else []


def parse_created_at(val: Any) -> int:
    """Дата создания сделки Битрикс24 (createdTime) → unix-время в секундах.

    Принимает ISO-строку со смещением («2026-10-27T06:58:59+03:00»), ISO без
    смещения, «2026-10-27 06:58:59», «2026-10-27» или unixtime. Неизвестный
    формат → 0 (в панели показывается «—»). Чистая функция, без I/O.
    """
    if val is None or val == "":
        return 0
    if isinstance(val, (int, float)):
        try:
            return int(val)
        except (ValueError, OverflowError):
            return 0
    s = str(val).strip()
    if not s:
        return 0
    d: dt.datetime | None = None
    try:
        d = dt.datetime.fromisoformat(s)
    except ValueError:
        for fmt in ("%Y-%m-%dT%H:%M:%S%z", "%Y-%m-%dT%H:%M:%S", "%Y-%m-%d %H:%M:%S", "%Y-%m-%d"):
            try:
                d = dt.datetime.strptime(s, fmt)  # noqa: DTZ007
                break
            except ValueError:
                continue
    if d is None:
        return 0
    if d.tzinfo is None:
        d = d.replace(tzinfo=dt.UTC)
    return int(d.timestamp())


def split_plates(values: list[str]) -> tuple[list[str], list[str]]:
    """Извлекает список валидных номеров и примечания из значений полей.

    Жильцы могут заполнять заявки произвольно:
      - один номер на поле
      - несколько через запятую, пробел, точку с запятой
      - номер с пояснениями («Р000ОН186 перезвоните»)
      - склеенные номера («X346PC43E482YA186»)
      - только цифры при удалении

    Возвращает:
      (plates, junk) — список уникальных номеров с сохранением порядка и список примечаний.
    """
    plates: list[str] = []
    junk: list[str] = []

    for v in values:
        raw = str(v)
        norm = normalize_plate(raw)
        found = _PLATE_RE.findall(norm)
        if found:
            for n in found:
                if n not in plates:
                    plates.append(n)
            # Проверяем, остался ли осмысленный остаток (примечание)
            rest = _SEP_RE.sub("", _PLATE_RE.sub("", norm))
            if len(rest) >= 2:
                junk.append(raw.strip())
        elif valid_plate(norm):
            if norm not in plates:
                plates.append(norm)
        else:
            s = raw.strip()
            if s:
                junk.append(s)

    return plates, junk


def park_name(park_value: Any) -> str:
    """Возвращает человекочитаемый адрес паркинга по ID значения списка CRM."""
    v = str(park_value).strip() if park_value is not None else ""
    return PARK_ADDR.get(v, f"паркинг {v}" if v else "—")


def get_default_cameras() -> list[dict]:
    """Возвращает список камер из реестра (domain/registry.py)."""
    from parking.domain.registry import CAMERAS

    return CAMERAS


def parking_by_address(park_value: Any, cameras: list[dict] | None = None) -> dict | None:
    """Сопоставляет значение списка «Адрес паркинга» с объектом конфигурации камеры."""
    cam_id = PARK_CAMERA.get(str(park_value).strip() if park_value is not None else "")
    if not cam_id:
        return None
    cam_list = cameras if cameras is not None else get_default_cameras()
    for c in cam_list:
        if c.get("id") == cam_id:
            return c
    return None


def status_for_stage(stage: str) -> str:
    """Возвращает унифицированный статус заявки для отображения в веб-панели."""
    if stage in DONE_STAGES:
        return "done"
    if stage in FAIL_STAGES:
        return "error"
    if stage in REVIEW_STAGES:
        return "review"
    if stage == NEW_STAGE:
        return "new"
    return "processing"


def ops_for_deal(adds: list[str], dels: list[str]) -> list[tuple[str, str, str]]:
    """Формирует список атомарных операций (op, plate, new_plate) по заявке.

    Правила:
      - Если есть и добавление, и удаление: попарная смена change(del[i], add[i]).
        Остаток добавляется add(extra) или удаляется remove(extra).
      - Если только добавление: add(p, "").
      - Если только удаление: remove(p, "").
    """
    ops: list[tuple[str, str, str]] = []
    if adds and dels:
        paired = min(len(adds), len(dels))
        for i in range(paired):
            ops.append(("change", dels[i], adds[i]))
        for extra in adds[paired:]:
            ops.append(("add", extra, ""))
        for extra in dels[paired:]:
            ops.append(("remove", extra, ""))
    elif adds:
        for p in adds:
            ops.append(("add", p, ""))
    elif dels:
        for p in dels:
            ops.append(("remove", p, ""))
    return ops


def parse_deal(item: dict, cameras: list[dict] | None = None) -> dict:
    """Разбирает «сырую» сделку из Битрикс24 в структурированный доменный объект.

    Чистая функция без побочных эффектов.
    """
    adds, add_junk = split_plates(field_list(item, F["add"]))
    dels, del_junk = split_plates(field_list(item, F["remove"]))
    junk = add_junk + del_junk

    place_list = field_list(item, F["place"])
    place = place_list[0] if place_list else ""

    park_list = field_list(item, F["park"])
    park = park_list[0] if park_list else ""

    if adds and dels:
        op = "change"
    elif adds:
        op = "add"
    elif dels:
        op = "remove"
    else:
        op = "unknown"

    cam = parking_by_address(park, cameras=cameras)

    if op == "change":
        plate_str = ", ".join(dels)
        new_str = ", ".join(adds)
    elif op == "remove":
        plate_str = ", ".join(dels)
        new_str = ""
    else:
        plate_str = ", ".join(adds)
        new_str = ""

    contact_id = (
        item.get("contactId")
        or item.get("CONTACT_ID")
        or ((item.get("contactIds") or [None])[0] if isinstance(item.get("contactIds"), list) else None)
    )

    return {
        "deal_id": item.get("id"),
        "created_at": parse_created_at(item.get("createdTime") or item.get("CREATED_TIME")),
        "stage_id": item.get("stageId"),
        "category_id": item.get("categoryId", CATEGORY),
        "op": op,
        "adds": adds,
        "dels": dels,
        "junk": junk,
        "plate": plate_str,
        "new_plate": new_str,
        "note": "; ".join(junk),
        "place": place,
        "park": park_name(park),
        "park_id": str(park),
        "camera_id": cam["id"] if cam else "",
        "camera_name": cam.get("name", "") if cam else "",
        "contact_id": contact_id,
        "title": item.get("title", ""),
    }


def can_move_to_won(current_stage: str, moved_won: bool) -> tuple[bool, str]:
    """Проверяет допустимость перевода заявки в статус C1:WON.

    Защита от дублирования сообщений жильцам:
      - Перевод разрешен строго из стадии C1:NEW.
      - Если флаг moved_won уже True, повторный перевод запрещен.

    Возвращает:
      (allowed, reason)
    """
    if moved_won:
        return False, "already_moved"
    if current_stage and current_stage != NEW_STAGE:
        return False, f"stage_is_{current_stage}"
    return True, "ok"


def mask_pii(val: str, pii_type: str = "auto") -> str:
    """Маскирует персональные данные (ПДн) для безопасного вывода в лог
    согласно правилу 7 docs/engineering-standards.md (ФИО, телефоны, госномера).
    """
    if not val:
        return ""
    s = str(val).strip()

    # 1. Телефон: +7 900 000-12-34 -> +7 999 *** ** 67
    digits = re.sub(r"\D", "", s)
    if (len(digits) == 11 and digits.startswith(("7", "8"))) or pii_type == "phone":
        if len(s) >= 10:
            return s[:6] + " *** ** " + s[-2:]
        return "***"

    # 2. Госномер: P000OH186 -> P967**186 или A000AA00 -> A123**77
    norm = normalize_plate(s)
    if _PLATE_RE.fullmatch(norm) or pii_type == "plate":
        m = re.match(r"^([ABEKMHOPCTYX]\d{3})[ABEKMHOPCTYX]{2}(\d{2,3})$", norm)
        if m:
            return f"{m.group(1)}**{m.group(2)}"
        if len(norm) >= 6:
            return norm[:3] + "**" + norm[-2:]
        return norm[:2] + "**"

    # 3. ФИО: Иванов Иван Иванович -> Иванов И. И.
    parts = s.split()
    if len(parts) >= 2 and all(p.isalpha() for p in parts) or pii_type == "fio":
        initials = " ".join(f"{p[0]}." for p in parts[1:])
        return f"{parts[0]} {initials}"

    return s
