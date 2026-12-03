"""intercom_service.py — обёртка подсистемы домофонии (Beward DKS20211) для One Dashboard.

Все модули домофонии лежат в services/panel/intercom/. В 10.7b домофония перенесена как есть
со своим доступом к Битрикс24. Транспорт выбирается переменной B24_TRANSPORT: direct (по
умолчанию) — прямой вебхук портала (B24_WEBHOOK_URL); gateway — через bitrix-gateway
(клиент clients/python/bitrix_gateway, токен BITRIX_GW_TOKEN_PANEL).
"""

from __future__ import annotations

import datetime
import os
import re
import sys
import threading
import time
from pathlib import Path
from typing import Any

from panel import smb as ic_smb
from panel.store import Store

HERE = Path(__file__).resolve().parent
INTERCOM_DIR = HERE.parents[1] / "intercom"
if INTERCOM_DIR.is_dir() and str(INTERCOM_DIR) not in sys.path:
    sys.path.insert(0, str(INTERCOM_DIR))

try:
    import autoadd as ic_autoadd  # type: ignore[import-not-found]
    import b24_client as ic_b24_client  # type: ignore[import-not-found]
    import client as ic_client  # type: ignore[import-not-found]
    import codeadd as ic_codeadd  # type: ignore[import-not-found]
    import devices as ic_devices  # type: ignore[import-not-found]
    import faces as ic_faces  # type: ignore[import-not-found]
    import ktotam as ic_ktotam  # type: ignore[import-not-found]
    import logs as ic_logs  # type: ignore[import-not-found]
    import mifare as ic_mifare  # type: ignore[import-not-found]
    import srvcodes as ic_srvcodes  # type: ignore[import-not-found]
    INTERCOM_OK = True
except Exception:
    ic_autoadd = ic_b24_client = ic_client = ic_codeadd = ic_devices = ic_faces = ic_logs = ic_srvcodes = ic_mifare = ic_ktotam = None  # type: ignore[assignment]
    INTERCOM_OK = False


def ic_smb_available() -> bool:
    """Доступна ли библиотека SMB (smbclient) в образе панели."""
    try:
        return bool(ic_smb.available())
    except Exception:  # noqa: BLE001
        return False


def check_transport(probe: bool = False) -> tuple[list[str], list[str]]:
    """(ошибки, предупреждения) настройки транспорта Битрикс24 домофонии при старте.

    Для режима gateway проверяются адрес, токен и зависимости клиента, а при
    probe=True — что шлюз принимает токен панели. Домофонию трогаем, только когда она
    включена (INTERCOM_ENABLED=true): в теневом стеке панель в Битрикс24 не ходит.
    """
    if not INTERCOM_OK or ic_b24_client is None:
        return [], []
    try:
        return ic_b24_client.check_transport(probe=probe)
    except Exception as exc:  # noqa: BLE001
        return [f"домофония: проверка транспорта Битрикс24 не удалась: {exc}"], []


class IntercomService:
    def __init__(self, store: Store, logs_dir: Path | None = None, enabled: bool = False,
                 ktotam: Any = None, share_env: Any = None) -> None:
        self.store = store
        self.logs_dir = logs_dir or (HERE.parents[1] / "intercom-logs")
        self.enabled = enabled
        self._ic_engine: Any = None
        self._ic_code_engine: Any = None
        self._ktotam = ktotam  # KtoTamClient | None (раздел «КТО-ТАМ»)
        # Настройки шары из окружения (services/panel/.env) — запасные/начальные.
        # Рабочие значения задаются в панели и хранятся в базе (settings).
        self._share_env = share_env
        # Фоновый монитор панелей: раз в monitor_interval проверяет все устройства.
        self._mon_lock = threading.Lock()
        self._mon_thread: threading.Thread | None = None
        self._mon_stop = threading.Event()
        self._mon_last: dict[str, Any] = {}
        self.monitor_interval = 60
        # Планировщик автобекапа в шару: своё время (HH:MM) и выключатель.
        self._bk_lock = threading.Lock()
        self._bk_thread: threading.Thread | None = None
        self._bk_stop = threading.Event()
        self._bk_last_date = ""

    # ---------- КТО-ТАМ (просмотр: дерево объектов, коды, жильцы) ----------
    def ktotam_available(self) -> bool:
        return ic_ktotam is not None and self._ktotam is not None and getattr(self._ktotam, "configured", False)

    def ktotam_status(self) -> dict[str, Any]:
        if not self.ktotam_available():
            return {"ok": False, "error": "КТО-ТАМ не настроен (нет логина/пароля)"}
        try:
            w = self._ktotam.whoami()
            tree = self._ktotam.tree()
            devices = ic_ktotam.flatten_tree(tree) if ic_ktotam else []
            houses = {(d["street"], d["house"]) for d in devices}
            return {"ok": True, "is_login": w.get("is_login", False), "session": w.get("session", {}),
                    "houses": len(houses), "devices": len(devices)}
        except Exception as exc:  # noqa: BLE001
            return {"ok": False, "error": str(exc)}

    def ktotam_tree(self) -> dict[str, Any]:
        if not self.ktotam_available():
            return {"ok": False, "error": "КТО-ТАМ не настроен", "devices": []}
        try:
            tree = self._ktotam.tree()
            devices = ic_ktotam.flatten_tree(tree)
            self.store.log("info", "intercom", f"КТО-ТАМ: дерево — устройств {len(devices)}")
            return {"ok": True, "devices": devices}
        except Exception as exc:  # noqa: BLE001
            return {"ok": False, "error": str(exc), "devices": []}

    def ktotam_codes(self, *, device_id: str = "", building_id: str = "",
                     apartment: str = "", fullname: str = "", limit: int = 200) -> dict[str, Any]:
        if not self.ktotam_available():
            return {"ok": False, "error": "КТО-ТАМ не настроен", "codes": []}
        try:
            codes = self._ktotam.door_codes(offset=0, limit=limit, device_id=device_id,
                                            building_id=building_id, apartment_number=apartment,
                                            fullname=fullname)
            self.store.log("info", "intercom", f"КТО-ТАМ: коды — {len(codes)} (device={device_id or '-'})")
            return {"ok": True, "codes": codes}
        except Exception as exc:  # noqa: BLE001
            return {"ok": False, "error": str(exc), "codes": []}

    def _ktotam_enrich(self, rows: list[dict[str, Any]], device_id: Any,
                       house: str = "") -> None:
        """Дополняет строки жильцов квартирой и кодом (in-place).

        Квартира/ФИО — из apartments_list по user_id; код — дверной (door_codes) по номеру
        квартиры, иначе код активации квартиры (activation_password).
        """
        if not device_id or not rows:
            return
        try:
            apts = self._ktotam.apartments(device_id=device_id, offset=0, limit=1000)
        except Exception:  # noqa: BLE001
            apts = []
        try:
            codes = self._ktotam.door_codes(device_id=device_id, offset=0, limit=1000)
        except Exception:  # noqa: BLE001
            codes = []
        by_user = {str(a.get("user_id")): a for a in apts if a.get("user_id")}
        door_by_apt = {str(c.get("apartment_number")): c.get("door_code") for c in codes if c.get("door_code")}
        for r in rows:
            r["device_id"] = str(device_id)
            if house:
                r["house"] = house
            a = by_user.get(str(r.get("user_id")))
            apt = a.get("apartment_number") if a else r.get("apartment_number")
            if apt:
                r["apartment_number"] = apt
                r["code"] = door_by_apt.get(str(apt)) or (a.get("activation_password") if a else "") or ""
            if a:
                r["apartment_id"] = a.get("apartment_id")
                r["status"] = a.get("status") or ""

    def ktotam_residents(self, *, fio: str = "", device_id: str = "", limit: int = 100) -> dict[str, Any]:
        """Поиск жильцов по ФИО с квартирой и кодом. КТО-ТАМ ищет по конкретному устройству;
        если оно не задано — перебираем все устройства дерева и объединяем результат."""
        if not self.ktotam_available():
            return {"ok": False, "error": "КТО-ТАМ не настроен", "residents": []}
        if not fio:
            return {"ok": False, "error": "укажите ФИО", "residents": []}
        try:
            if device_id:
                res = self._ktotam.residents(fio=fio, device_id=device_id, offset=0, limit=limit)
                self._ktotam_enrich(res, device_id)
                self.store.log("info", "intercom", f"КТО-ТАМ: жильцы — {len(res)} (fio={fio})")
                return {"ok": True, "residents": res}
            # по всем устройствам дерева
            tree = self._ktotam.tree()
            devices = ic_ktotam.flatten_tree(tree) if ic_ktotam else []
            out: list[dict[str, Any]] = []
            seen: set[str] = set()
            for d in devices:
                did = d.get("device_idi")
                if not did:
                    continue
                house = f"{d.get('street','')} д.{d.get('house','')} {d.get('entrance','')}".strip()
                try:
                    part = self._ktotam.residents(fio=fio, device_id=did, offset=0, limit=limit)
                except Exception:  # noqa: BLE001
                    continue
                self._ktotam_enrich(part, did, house)
                for r in part:
                    key = str(r.get("user_id") or r.get("phone") or "") + "|" + str(r.get("apartment_number") or "")
                    if key in seen:
                        continue
                    seen.add(key)
                    out.append(r)
            self.store.log("info", "intercom", f"КТО-ТАМ: жильцы по всем панелям — {len(out)} (fio={fio})")
            return {"ok": True, "residents": out, "devices": len(devices)}
        except Exception as exc:  # noqa: BLE001
            return {"ok": False, "error": str(exc), "residents": []}

    def ktotam_update_resident(self, *, apartment_id: str, user_id: str, apartment_number: str,
                               lastname: str = "", firstname: str = "", patronymic: str = "",
                               phone: str = "") -> dict[str, Any]:
        """Правка ФИО/телефона собственника в КТО-ТАМ (как кнопка «Сохранить»).

        ВНИМАНИЕ: запись идёт в внешнюю платформу КТО-ТАМ и НЕ подчиняется теневому
        гейту INTERCOM_ENABLED (тот заперты только записи в панели Beward). Пока
        КТО-ТАМ явно вынесен за теневой стек — это осознанное решение (см.
        services/panel/README.md, раздел «КТО-ТАМ и теневой режим»).
        """
        if not self.ktotam_available():
            return {"ok": False, "error": "КТО-ТАМ не настроен"}
        try:
            r = self._ktotam.update_resident(apartment_id=apartment_id, user_id=user_id,
                                             apartment_number=apartment_number, lastname=lastname,
                                             firstname=firstname, patronymic=patronymic, phone=phone)
            self.store.log("info", "intercom",
                           f"КТО-ТАМ: изменён жилец apartment_id={apartment_id} user_id={user_id}")
            return r
        except Exception as exc:  # noqa: BLE001
            return {"ok": False, "error": str(exc)}

    def ktotam_deactivate_apartment(self, *, apartment_id: str) -> dict[str, Any]:
        """Удаление собственника (деактивация квартиры) в КТО-ТАМ.

        ВНИМАНИЕ: запись идёт в внешнюю платформу КТО-ТАМ и НЕ подчиняется теневому
        гейту INTERCOM_ENABLED — см. ktotam_update_resident и README панели.
        """
        if not self.ktotam_available():
            return {"ok": False, "error": "КТО-ТАМ не настроен"}
        try:
            r = self._ktotam.deactivate_apartment(apartment_id=apartment_id)
            self.store.log("info", "intercom", f"КТО-ТАМ: удалён собственник apartment_id={apartment_id}")
            return r
        except Exception as exc:  # noqa: BLE001
            return {"ok": False, "error": str(exc)}

    def ktotam_table(self, *, device_id: str = "", building_id: str = "") -> dict[str, Any]:
        """Полная таблица панели: ВСЕ квартиры (жильцы/телефон) + дверные коды (где есть).

        Источники: apartments_list (все квартиры, ФИО, activation_password) и
        get_door_codes_list (дверной код). Код квартиры = door_code или activation_password.
        """
        if not self.ktotam_available():
            return {"ok": False, "error": "КТО-ТАМ не настроен", "rows": []}
        try:
            apts = self._ktotam.apartments(device_id=device_id, building_id=building_id, offset=0, limit=1000)
            codes = self._ktotam.door_codes(device_id=device_id, building_id=building_id, offset=0, limit=1000)
            by_apt: dict[str, dict[str, Any]] = {str(c.get("apartment_number")): c for c in codes}
            rows: list[dict[str, Any]] = []
            seen: set[str] = set()
            for a in apts:
                num = str(a.get("apartment_number"))
                seen.add(num)
                c = by_apt.get(num) or {}
                fio = " ".join(str(x) for x in (a.get("lastname"), a.get("firstname"), a.get("patronymic")) if x)
                cfio = " ".join(str(x) for x in (c.get("lastname"), c.get("firstname"), c.get("patronymic")) if x)
                rows.append({"apartment": num, "fio": fio or cfio,
                             "lastname": a.get("lastname") or "", "firstname": a.get("firstname") or "",
                             "patronymic": a.get("patronymic") or "",
                             "phone": a.get("phone") or "",
                             "code": c.get("door_code") or a.get("activation_password") or "",
                             "has_door_code": bool(c.get("door_code")),
                             "apartment_id": a.get("apartment_id") or "",
                             "user_id": a.get("user_id") or "",
                             "status": a.get("status") or c.get("status") or ""})
            # коды по квартирам, которых нет в списке квартир
            for num, c in by_apt.items():
                if num in seen:
                    continue
                cfio = " ".join(str(x) for x in (c.get("lastname"), c.get("firstname"), c.get("patronymic")) if x)
                rows.append({"apartment": num, "fio": cfio, "phone": "",
                             "lastname": c.get("lastname") or "", "firstname": c.get("firstname") or "",
                             "patronymic": c.get("patronymic") or "",
                             "code": c.get("door_code") or "", "has_door_code": True,
                             "apartment_id": "", "user_id": "",
                             "status": c.get("status") or ""})
            rows.sort(key=lambda r: (len(r["apartment"]), r["apartment"]))
            self.store.log("info", "intercom",
                           f"КТО-ТАМ: таблица device={device_id or building_id} — строк {len(rows)}")
            return {"ok": True, "rows": rows, "amount": len(rows)}
        except Exception as exc:  # noqa: BLE001
            return {"ok": False, "error": str(exc), "rows": []}

    # ---------- постоянный мониторинг всех панелей ----------
    def monitor_start(self, interval: int = 60) -> dict[str, Any]:
        """Запускает фоновый опрос всех панелей раз в interval секунд (идемпотентно)."""
        if not INTERCOM_OK or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        self.monitor_interval = max(15, int(interval))
        self.store.set_setting("ic_monitor_interval", str(self.monitor_interval))
        self.store.set_setting("ic_monitor_on", "1")
        with self._mon_lock:
            if self._mon_thread and self._mon_thread.is_alive():
                return {"ok": True, "running": True, "interval": self.monitor_interval}
            self._mon_stop.clear()
            self._mon_thread = threading.Thread(target=self._monitor_loop, daemon=True)
            self._mon_thread.start()
        self.store.log("info", "intercom", f"мониторинг панелей запущен, интервал {self.monitor_interval} с")
        return {"ok": True, "running": True, "interval": self.monitor_interval}

    def monitor_stop(self) -> dict[str, Any]:
        with self._mon_lock:
            self._mon_stop.set()
            self._mon_thread = None
        self.store.set_setting("ic_monitor_on", "0")
        self.store.log("info", "intercom", "мониторинг панелей остановлен")
        return {"ok": True, "running": False}

    def mifare_poll_state(self) -> dict[str, Any]:
        """Настройки автосбора меток Mifare (в фоне, с записью в БД)."""
        return {
            "on": self.store.get_setting("ic_mifare_poll_on", "1") == "1",
            "interval": max(300, int(self.store.get_setting("ic_mifare_poll_interval", "3600") or "3600")),
        }

    def mifare_poll_set(self, on: bool | None = None, interval: int | None = None) -> dict[str, Any]:
        """Включает/выключает автосбор меток и задаёт его интервал. Работает в
        составе фонового мониторинга панелей (monitor_start)."""
        if on is not None:
            self.store.set_setting("ic_mifare_poll_on", "1" if on else "0")
        if interval is not None:
            self.store.set_setting("ic_mifare_poll_interval", str(max(300, int(interval))))
        self.store.log("info", "intercom", f"автосбор меток: {self.mifare_poll_state()}")
        return self.mifare_poll_state()

    def events_poll_state(self) -> dict[str, Any]:
        """Настройки автосбора событий домофонии (в фоне, с записью в БД)."""
        return {
            "on": self.store.get_setting("ic_events_poll_on", "1") == "1",
            "interval": max(300, int(self.store.get_setting("ic_events_poll_interval", "900") or "900")),
        }

    def events_poll_set(self, on: bool | None = None, interval: int | None = None) -> dict[str, Any]:
        """Включает/выключает автосбор событий и задаёт интервал (в составе монитора панелей)."""
        if on is not None:
            self.store.set_setting("ic_events_poll_on", "1" if on else "0")
        if interval is not None:
            self.store.set_setting("ic_events_poll_interval", str(max(300, int(interval))))
        self.store.log("info", "intercom", f"автосбор событий: {self.events_poll_state()}")
        return self.events_poll_state()

    def monitor_status(self) -> dict[str, Any]:
        alive = bool(self._mon_thread and self._mon_thread.is_alive())
        return {
            "running": alive,
            "interval": self.monitor_interval,
            "last": self._mon_last,
            "on": self.store.get_setting("ic_monitor_on", "1") == "1",
            "mifare": self.mifare_poll_state(),
            "events": self.events_poll_state(),
        }

    def _monitor_loop(self) -> None:
        """Цикл опроса: сразу и далее каждые monitor_interval секунд.

        Дополнительно ведёт автосбор меток Mifare и событий домофонии с записью
        в БД (как автоопрос микротиков): свои интервалы и выключатели, отдельные
        от проверки связи.
        """
        last_mifare = 0.0
        last_events = 0.0
        while not self._mon_stop.is_set():
            try:
                res = self.check(None)  # список по всем панелям
                online = sum(1 for r in res if r.get("online"))
                self._mon_last = {
                    "ts": datetime.datetime.now(datetime.UTC).isoformat(timespec="seconds"),
                    "total": len(res),
                    "online": online,
                    "offline": len(res) - online,
                }
            except Exception as exc:  # noqa: BLE001
                self._mon_last = {"ts": datetime.datetime.now(datetime.UTC).isoformat(timespec="seconds"),
                                  "error": type(exc).__name__}
            # Автосбор меток Mifare → БД (реже, своим интервалом).
            try:
                if self.store.get_setting("ic_mifare_poll_on", "1") == "1":
                    iv_mif = max(300, int(self.store.get_setting("ic_mifare_poll_interval", "3600") or "3600"))
                    if time.time() - last_mifare >= iv_mif:
                        coll = self.mifare_collect()
                        if coll.get("ok"):
                            self.mifare_save(coll.get("items") or [], updated_by="автоопрос")
                        last_mifare = time.time()
                        self._mon_last = {**(self._mon_last or {}),
                                          "mifare_ts": datetime.datetime.now(datetime.UTC).isoformat(timespec="seconds"),
                                          "mifare_cards": coll.get("cards", 0)}
            except Exception as exc:  # noqa: BLE001
                self.store.log("warn", "intercom", f"автосбор меток не удался: {type(exc).__name__}")
            # Автосбор событий домофонии → БД (своим интервалом).
            try:
                if self.store.get_setting("ic_events_poll_on", "1") == "1":
                    iv_ev = max(300, int(self.store.get_setting("ic_events_poll_interval", "900") or "900"))
                    if time.time() - last_events >= iv_ev:
                        res = self.events_collect()
                        last_events = time.time()
                        self._mon_last = {**(self._mon_last or {}),
                                          "events_ts": datetime.datetime.now(datetime.UTC).isoformat(timespec="seconds"),
                                          "events_added": res.get("added", 0)}
            except Exception as exc:  # noqa: BLE001
                self.store.log("warn", "intercom", f"автосбор событий не удался: {type(exc).__name__}")
            self._mon_stop.wait(self.monitor_interval)

    def monitor_autostart(self) -> None:
        """Автозапуск при старте: если мониторинг был включён — поднять снова."""
        if not self.is_available():
            return
        if self.store.get_setting("ic_monitor_on", "1") == "1":
            iv = int(self.store.get_setting("ic_monitor_interval", "60") or "60")
            self.monitor_start(iv)

    def is_available(self) -> bool:
        return INTERCOM_OK

    def is_enabled(self) -> bool:
        return self.enabled and INTERCOM_OK

    @staticmethod
    def _log_base_name(dev: dict[str, Any]) -> str:
        """Читаемое имя файла лога: <объект>_<подъезд>_<ip>.

        Прим.: «Белый яр, Единство 10» + «1 подъезд» + «11.100.10.73» →
        «Белый-яр-Единство-10_1-подъезд_11.100.10.73». Пробелы, запятые и прочие
        неудобные для файловой системы символы заменяются на дефис, поля разделяются
        подчёркиванием — так по имени сразу видно, какому домофону принадлежит лог.
        """
        def clean(value: Any) -> str:
            s = re.sub(r"[^\w\-]+", "-", str(value or "").strip())
            return s.strip("-") or "без-имени"
        return f"{clean(dev.get('site'))}_{clean(dev.get('entrance'))}_{dev.get('host', '')}"

    @staticmethod
    def _host_from_log_name(fname: str) -> str:
        """IP домофона из имени файла лога.

        Новый формат содержит IP как есть (…_11.100.10.73-20261125-085359.txt);
        старый формат — машинный id (iw-11-100-10-73-…): IP собирается из его частей.
        """
        m = re.search(r"(\d{1,3}(?:\.\d{1,3}){3})", fname)
        if m:
            return m.group(1)
        m = re.search(r"iw-(\d+)-(\d+)-(\d+)-(\d+)", fname)
        if m:
            return ".".join(m.groups())
        return ""

    @staticmethod
    def _public_device(dev: dict[str, Any]) -> dict[str, Any]:
        """Публичное представление панели: без пароля (и логина-секрета) панели.

        Пароль нужен только для внутренних вызовов CGI (creds); наружу через API он
        не отдаётся — как в check()/device_firmware(), где поля собираются явно.
        """
        return {k: v for k, v in dev.items() if k not in ("password",)}

    def devices(self) -> list[dict[str, Any]]:
        if not INTERCOM_OK or ic_devices is None:
            return []
        return [self._public_device(d) for d in ic_devices.all_devices()]

    # ---------- бэкап панелей домофонов ----------
    def backup_make(self) -> dict[str, Any]:
        """Снимает бэкап всех панелей (конфиг + метки + коды) одной операцией."""
        try:
            import backup as ic_backup  # type: ignore[import-not-found]
        except Exception as exc:  # noqa: BLE001
            return {"ok": False, "error": f"модуль бэкапа недоступен: {exc}"}
        res = ic_backup.make_backup()
        self.store.log("info", "intercom",
                       f"бэкап домофонии: {res.get('file')} — панелей {res.get('panels_ok')}/"
                       f"{res.get('panels')}, меток {res.get('mifare_total')}")
        return res

    def backup_list(self) -> list[dict[str, Any]]:
        try:
            import backup as ic_backup  # type: ignore[import-not-found]
        except Exception:  # noqa: BLE001
            return []
        return ic_backup.list_backups()

    def backup_import_files(self) -> dict[str, Any]:
        """Файлы для прямой загрузки в панель (CSV меток) — в обход панели."""
        try:
            import backup as ic_backup  # type: ignore[import-not-found]
        except Exception:  # noqa: BLE001
            return {"dir": "", "files": []}
        return {"dir": ic_backup.DEFAULT_IMPORT_DIR,
                "files": ic_backup.list_import_files()}

    def backup_import_path(self, file_name: str) -> str | None:
        try:
            import backup as ic_backup  # type: ignore[import-not-found]
        except Exception:  # noqa: BLE001
            return None
        return ic_backup.import_file_path(file_name)

    def backup_restore(self, filename: str, panel_id: str = "", dry_run: bool = True) -> dict[str, Any]:
        """Восстановление из бэкапа (по умолчанию — теневой режим)."""
        try:
            import backup as ic_backup  # type: ignore[import-not-found]
        except Exception as exc:  # noqa: BLE001
            return {"ok": False, "error": f"модуль бэкапа недоступен: {exc}"}
        path = os.path.join(ic_backup.DEFAULT_BACKUP_DIR, os.path.basename(filename))
        if not os.path.isfile(path):
            return {"ok": False, "error": "файл бэкапа не найден"}
        data = ic_backup.read_backup(path)
        targets = [p.get("panel_id") for p in data.get("panels", [])]
        if panel_id:
            targets = [panel_id]
        results = [ic_backup.restore_panel(pid, data, dry_run=dry_run) for pid in targets]
        self.store.log("info", "intercom",
                       f"восстановление домофонии из {filename}: панелей {len(results)}, dry_run={dry_run}")
        return {"ok": all(r.get("ok") for r in results) if results else False, "results": results}

    # ---------- автобекап домофонов в сетевую шару (SMB) ----------
    # Настройки шары хранятся в базе (задаются в панели). Если поле в базе пусто,
    # берётся значение из окружения (services/panel/.env) — как начальное/запасное.
    def _share_value(self, key: str, env_value: Any) -> str:
        v = self.store.get_setting(f"ic_bk_share_{key}", "") or ""
        if v:
            return v
        return str(env_value or "")

    def _share_settings(self) -> dict[str, str]:
        env = self._share_env
        return {
            "host": self._share_value("host", getattr(env, "host", "")),
            "share": self._share_value("share", getattr(env, "share", "")),
            "path": self._share_value("path", getattr(env, "base", "")),
            "user": self._share_value("user", getattr(env, "user", "")),
            "password": self._share_value("password", getattr(env, "password", "")),
            "domain": self._share_value("domain", getattr(env, "domain", "")),
            "port": self._share_value("port", getattr(env, "port", 445)) or "445",
        }

    def _make_share(self) -> Any:
        """Собирает клиент шары из текущих настроек (None — если не заданы сервер/ресурс)."""
        from panel.smb import SmbShare

        s = self._share_settings()
        if not s["host"] or not s["share"]:
            return None
        try:
            port = int(s["port"])
        except ValueError:
            port = 445
        return SmbShare(host=s["host"], share=s["share"], base=s["path"], user=s["user"],
                        password=s["password"], domain=s["domain"], port=port)

    def backup_share_state(self) -> dict[str, Any]:
        """Настройки автобекапа в шару (пароль наружу НЕ отдаётся — только флаг)."""
        s = self._share_settings()
        return {
            "available": ic_smb_available(),
            "configured": bool(s["host"] and s["share"]),
            "host": s["host"], "share": s["share"], "path": s["path"],
            "user": s["user"], "domain": s["domain"], "port": int(s["port"] or 445),
            "password_set": bool(s["password"]),
            "on": self.store.get_setting("ic_bk_share_on", "0") == "1",
            "time": self.store.get_setting("ic_bk_share_time", "03:00") or "03:00",
            "keep": int(self.store.get_setting("ic_bk_share_keep", "7") or "7"),
            "last": self.store.get_setting("ic_bk_share_last", "") or "",
            "last_result": self.store.get_setting("ic_bk_share_last_result", "") or "",
        }

    def backup_share_set(self, *, on: bool | None = None, time_: str | None = None,
                         keep: int | None = None, host: str | None = None, share: str | None = None,
                         path: str | None = None, user: str | None = None, password: str | None = None,
                         domain: str | None = None, port: int | None = None) -> dict[str, Any]:
        """Меняет настройки автобекапа в шару (папка, учётные данные, расписание, хранение).

        password: None — не менять; "" — очистить; иначе — новое значение (в логи не пишется).
        """
        if on is not None:
            self.store.set_setting("ic_bk_share_on", "1" if on else "0")
        if time_ is not None:
            t = (time_ or "").strip()
            if not re.fullmatch(r"\d{2}:\d{2}", t):
                return {"ok": False, "error": "время в формате ЧЧ:ММ"}
            self.store.set_setting("ic_bk_share_time", t)
        if keep is not None:
            self.store.set_setting("ic_bk_share_keep", str(max(0, int(keep))))
        for key, val in (("host", host), ("share", share), ("path", path),
                         ("user", user), ("domain", domain)):
            if val is not None:
                self.store.set_setting(f"ic_bk_share_{key}", (val or "").strip())
        if port is not None:
            self.store.set_setting("ic_bk_share_port", str(max(1, min(65535, int(port)))))
        if password is not None:
            self.store.set_setting("ic_bk_share_password", password)
        if self.backup_share_state()["on"]:
            self.backup_share_start()
        else:
            self.backup_share_stop()
        st = self.backup_share_state()
        self.store.log("info", "intercom",
                       f"автобекап в шару: включено={st['on']} хост={st['host']} "
                       f"ресурс={st['share']} путь={st['path']} пользователь={st['user']}")
        return {"ok": True, **st}

    def backup_share_test(self) -> dict[str, Any]:
        """Проверка подключения к шаре: пробует создать/прочитать базовую папку."""
        share = self._make_share()
        if share is None:
            return {"ok": False, "error": "не заданы сервер и ресурс шары"}
        try:
            return {"ok": True, "files": share.list_files()}
        except Exception as exc:  # noqa: BLE001
            return {"ok": False, "error": str(exc)}

    def _device_folder(self, dev: dict[str, Any]) -> str:
        """Имя папки домофона на шаре: «<Объект>_<Подъезд>» (без недопустимых символов)."""
        return self._log_base_name(dev)

    def backup_share_run(self) -> dict[str, Any]:
        """Снимает бэкапы всех панелей и кладёт их в шару: в папку каждого домофона —
        JSON-бэкап и CSV меток. Возвращает отчёт по каждой панели."""
        if ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        share = self._make_share()
        if share is None:
            return {"ok": False, "error": "шара не настроена: задайте сервер и ресурс"}
        try:
            import backup as ic_backup  # type: ignore[import-not-found]
        except Exception as exc:  # noqa: BLE001
            return {"ok": False, "error": f"модуль бэкапа недоступен: {exc}"}
        keep = int(self.store.get_setting("ic_bk_share_keep", "7") or "7")
        stamp = time.strftime("%Y%m%d-%H%M%S")
        items: list[dict[str, Any]] = []
        written = errors = 0
        for dev in ic_devices.all_devices():
            folder = self._device_folder(dev)
            item = {"panel_id": dev.get("id", ""), "site": dev.get("site", ""),
                    "entrance": dev.get("entrance", ""), "host": dev.get("host", ""),
                    "ok": False, "error": "", "files": []}
            try:
                entry = ic_backup.panel_snapshot(dev)
                payload = {"meta": {"kind": "intercom-beward", "panel": folder,
                                    "created": datetime.datetime.now().isoformat(timespec="seconds"),
                                    "format": 1},
                           "panels": [entry]}
                data = json.dumps(payload, ensure_ascii=False, indent=1).encode("utf-8")
                jname = f"intercom-backup-{stamp}.json"
                share.write_bytes(jname, data, folder)
                item["files"].append(jname)
                csv = ic_backup.panel_csv(entry)
                if csv:
                    cname = f"mifare-{stamp}.csv"
                    share.write_bytes(cname, csv, folder)
                    item["files"].append(cname)
                # ротация старых копий в папке домофона (только наши файлы)
                if keep > 0:
                    self._prune_share_folder(share, folder, keep)
                item["ok"] = bool(entry.get("ok"))
                item["error"] = entry.get("error", "")
                written += 1
            except Exception as exc:  # noqa: BLE001
                item["error"] = str(exc)
                errors += 1
            items.append(item)
        ok = errors == 0
        self.store.set_setting("ic_bk_share_last", datetime.datetime.now().isoformat(timespec="seconds"))
        self.store.set_setting("ic_bk_share_last_result",
                               f"ok {written}" if ok else f"ошибок {errors} из {len(items)}")
        self.store.log("info", "intercom", f"автобекап в шару: панелей {written}, ошибок {errors}")
        return {"ok": ok, "written": written, "errors": errors, "items": items}

    def _prune_share_folder(self, share: Any, folder: str, keep: int) -> None:
        """Оставляет в папке домофона `keep` последних наших бэкапов (JSON), удаляя старые.

        Удаляются только файлы с нашим шаблоном имени (intercom-backup-*.json);
        чужие файлы в шаре не трогаются."""
        try:
            files = share.list_files(folder)
        except Exception:  # noqa: BLE001
            return
        jsons = sorted((f for f in files if f["file"].startswith("intercom-backup-")),
                       key=lambda f: f["file"], reverse=True)
        for old in jsons[keep:]:
            try:
                share.remove(old["file"], folder)
            except Exception:  # noqa: BLE001
                pass

    def backup_share_start(self) -> dict[str, Any]:
        """Запускает фоновый планировщик автобекапа в шару (идемпотентно)."""
        with self._bk_lock:
            if self._bk_thread and self._bk_thread.is_alive():
                return {"ok": True, "running": True}
            self._bk_stop.clear()
            self._bk_thread = threading.Thread(target=self._backup_loop, daemon=True)
            self._bk_thread.start()
        self.store.log("info", "intercom", "автобекап в шару: планировщик запущен")
        return {"ok": True, "running": True}

    def backup_share_stop(self) -> dict[str, Any]:
        with self._bk_lock:
            self._bk_stop.set()
            self._bk_thread = None
        return {"ok": True, "running": False}

    def _backup_loop(self) -> None:
        """Цикл планировщика: раз в 30 с проверяет наступление времени HH:MM (раз в сутки)."""
        while not self._bk_stop.is_set():
            try:
                if self.store.get_setting("ic_bk_share_on", "0") == "1":
                    now = datetime.datetime.now()
                    target = self.store.get_setting("ic_bk_share_time", "03:00") or "03:00"
                    today = now.strftime("%Y-%m-%d")
                    if now.strftime("%H:%M") == target and self._bk_last_date != today:
                        self._bk_last_date = today
                        self.backup_share_run()
            except Exception as exc:  # noqa: BLE001
                self.store.log("warn", "intercom", f"автобекап в шару не удался: {type(exc).__name__}")
            self._bk_stop.wait(30)

    def backup_share_autostart(self) -> None:
        """Автозапуск планировщика при старте, если автобекап был включён."""
        try:
            if self.store.get_setting("ic_bk_share_on", "0") == "1":
                self.backup_share_start()
        except Exception:  # noqa: BLE001
            pass

    def device_add(self, site: str, entrance: str, host: str, user: str = "admin",
                   password: str = "", ktotam_idi: str = "", kind: str = "beward") -> dict[str, Any]:
        """Добавляет панель (БД). Проверяет связь по TCP перед сохранением."""
        host = (host or "").strip()
        if not host:
            return {"ok": False, "error": "укажите IP/хост панели"}
        if not site.strip():
            return {"ok": False, "error": "укажите объект (дом)"}
        reachable = None
        if ic_client is not None:
            try:
                reachable, ms = ic_client.tcp_ok(host)
            except Exception:  # noqa: BLE001
                reachable = None
        self.store.add_intercom_device(site=site.strip(), entrance=entrance.strip(), host=host,
                                       user=(user or "admin").strip(), password=password or "",
                                       ktotam_idi=str(ktotam_idi or ""), kind=kind or "beward")
        self.store.log("info", "intercom", f"панель добавлена: {site} {entrance} ({host})")
        return {"ok": True, "host": host, "reachable": reachable}

    def device_remove(self, host: str) -> dict[str, Any]:
        """Удаляет панель, добавленную через панель (по host)."""
        host = (host or "").strip()
        if not host:
            return {"ok": False, "error": "не указан host"}
        removed = self.store.remove_intercom_device(host)
        self.store.log("info", "intercom", f"панель удалена: {host} ({'да' if removed else 'нет в БД'})")
        return {"ok": removed, "error": "" if removed else "панель не найдена в добавленных (из окружения не удаляются)"}

    def device_firmware(self, dev_id: str) -> dict[str, Any]:
        """Версия прошивки/модель/ID панели (по CGI systeminfo)."""
        if not INTERCOM_OK or ic_devices is None or ic_client is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        info = ic_client.cgi_get(dev["host"], "/cgi-bin/systeminfo_cgi?action=get", user, pwd)
        return {"ok": bool(info), "model": info.get("DeviceModel", ""),
                "software": info.get("SoftwareVersion", ""), "web": info.get("WebVersion", ""),
                "device_id": info.get("DeviceID", ""), "uptime": info.get("UpTime", "")}

    def check(self, dev_id: str | None = None) -> list[dict[str, Any]]:
        if not INTERCOM_OK or ic_devices is None:
            return []
        devs = ic_devices.all_devices()
        if dev_id:
            devs = [d for d in devs if d.get("id") == dev_id]
        if self.enabled:
            return [dict(ic_client.check_device(d)) for d in devs]
        # INTERCOM_ENABLED=false: проверка связи только по TCP без входа
        res = []
        for d in devs:
            host = d.get("host", "")
            ok, ms = ic_client.tcp_ok(host) if ic_client else (False, None)
            res.append({
                "id": d["id"],
                "site": d.get("site", ""),
                "entrance": d.get("entrance", ""),
                "host": host,
                "online": bool(ok),
                "tcp_ms": ms,
                "model": "",
                "software": "",
                "web": "",
                "device_id": "",
                "mac": "",
                "hostname": "",
                "uptime": "",
                "error": "проверка выключена в теневом стеке" if ok else "нет связи",
            })
        return res

    def logs(self, dev_id: str, limit: int = 500) -> dict[str, Any]:
        if not INTERCOM_OK or ic_devices is None:
            return {"error": "модуль домофонии недоступен", "rows": []}
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return {"error": "панель не найдена", "rows": []}
        if not self.enabled:
            return {"device": self._public_device(dev), "rows": [],
                    "error": "чтение логов с панели выключено в теневом стеке"}
        try:
            rows = ic_logs.read_device_log(dev)
        except Exception as exc:
            return {"error": str(exc), "rows": []}
        self.store.log("info", "intercom", f"лог домофона {dev_id}: {len(rows)} записей")
        return {"device": self._public_device(dev), "rows": rows[-limit:]}

    def logs_txt(self, dev_id: str) -> tuple[str, str]:
        if not INTERCOM_OK or ic_devices is None:
            return "error.txt", "модуль домофонии недоступен"
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return "error.txt", "панель не найдена"
        if not self.enabled:
            return f"log-{dev_id}.txt", "чтение логов с панели выключено в теневом стеке"
        rows = ic_logs.read_device_log(dev)
        fname = f"{self._log_base_name(dev)}-{time.strftime('%Y%m%d-%H%M%S')}.txt"
        return fname, str(ic_logs.rows_to_txt(dev, rows))

    def collect_logs(self) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        out_dir = str(self.logs_dir)
        os.makedirs(out_dir, exist_ok=True)
        ts = time.strftime("%Y%m%d-%H%M%S")
        saved = 0
        for dev in ic_devices.all_devices():
            try:
                rows = ic_logs.read_device_log(dev)
            except Exception:
                continue
            if not rows:
                continue
            path = os.path.join(out_dir, f"{self._log_base_name(dev)}-{ts}.txt")
            with open(path, "w", encoding="utf-8") as fh:
                fh.write(ic_logs.rows_to_txt(dev, rows))
            saved += 1
        self.store.set_setting("intercom_logs_last", ts)
        self.store.log("info", "intercom", f"автосбор логов: файлов {saved}")
        return {"ok": True, "files": saved, "dir": out_dir, "ts": ts}

    def log_files(self) -> list[dict[str, Any]]:
        """Список файлов автосбора логов с расшифровкой «какой это домофон».

        Объект/подъезд берутся по IP из имени файла: у новых файлов IP в имени, у
        старых (машинный id вида iw-11-100-10-73-…) — восстанавливается из частей.
        Файлы не переименовываются и не удаляются — только поясняются в списке.
        """
        out_dir = str(self.logs_dir)
        if not os.path.isdir(out_dir):
            return []
        by_host: dict[str, dict[str, Any]] = {}
        if INTERCOM_OK and ic_devices is not None:
            for d in ic_devices.all_devices():
                by_host[d.get("host", "")] = d
        items = []
        for f in os.listdir(out_dir):
            if not f.endswith(".txt"):
                continue
            p = os.path.join(out_dir, f)
            host = self._host_from_log_name(f)
            dev = by_host.get(host, {})
            items.append({
                "file": f,
                "size": os.path.getsize(p),
                "mtime": os.path.getmtime(p),
                "host": host,
                "site": dev.get("site", ""),
                "entrance": dev.get("entrance", ""),
                "device_id": dev.get("id", ""),
            })
        items.sort(key=lambda x: x["mtime"], reverse=True)
        return items[:300]

    def faces_list(self, dev_id: str) -> dict[str, Any]:
        if not INTERCOM_OK or ic_devices is None:
            return {"error": "модуль недоступен", "faces": []}
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return {"error": "панель не найдена", "faces": []}
        if not self.enabled:
            return {"device": self._public_device(dev), "faces": [],
                    "error": "просмотр лиц выключен в теневом стеке"}
        user, pwd = ic_devices.creds(dev)
        faces = ic_faces.list_faces(dev["host"], user, pwd)
        self.store.log("info", "intercom", f"список лиц @ {dev_id}: {len(faces)}")
        return {"device": self._public_device(dev), "faces": faces}

    def faces_search(self, query: str) -> dict[str, Any]:
        if not INTERCOM_OK or ic_devices is None:
            return {"error": "модуль недоступен", "results": []}
        if not self.enabled:
            return {"query": query, "count": 0, "results": [], "error": "поиск лиц выключен в теневом стеке"}
        q = (query or "").strip().lower()
        if not q:
            return {"query": "", "results": []}
        results = []
        for dev in ic_devices.all_devices():
            user, pwd = ic_devices.creds(dev)
            faces = ic_faces.list_faces(dev["host"], user, pwd)
            for f in faces:
                name = (f.get("name") or "").lower()
                ph = (f.get("phone") or "").lower()
                addr = (f.get("address") or "").lower()
                if q in name or q in ph or q in addr:
                    item = dict(f)
                    item["device_id"] = dev["id"]
                    item["site"] = dev["site"]
                    item["entrance"] = dev["entrance"]
                    results.append(item)
        return {"query": query, "count": len(results), "results": results}

    def face_photo(self, dev_id: str, face_id: str) -> tuple[int, bytes, str]:
        if not self.is_enabled():
            return 404, b"", "application/json"
        dev = ic_devices.by_id(dev_id)
        if not dev or not face_id:
            return 404, b"", "application/json"
        user, pwd = ic_devices.creds(dev)
        data = ic_faces.get_face_photo(dev["host"], user, pwd, face_id)
        if not data:
            return 404, b"", "application/json"
        return 200, data, "image/jpeg"

    def faces_add(
        self,
        dev_id: str,
        name: str,
        photo_path: str = "",
        target: str = "one",
        photo_bytes: bytes = b"",
        **kw: Any,
    ) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        devs = [ic_devices.by_id(dev_id)] if target == "one" else ic_devices.all_devices()
        results = []
        for d in devs:
            if not d:
                continue
            user, pwd = ic_devices.creds(d)
            r = ic_faces.add_face(d["host"], user, pwd, name, photo_path, photo_bytes=photo_bytes, **kw)
            r["site"] = d.get("site")
            r["entrance"] = d.get("entrance")
            results.append(r)
        ok = sum(1 for r in results if r.get("ok"))
        self.store.log("info", "intercom", f"добавление лица «{name}»: успешно {ok}/{len(results)}")
        return {"ok": ok > 0, "done": ok, "total": len(results), "results": results}

    def faces_set_photo(self, dev_id: str, face_id: str, name: str, photo_bytes: bytes, **kw: Any) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        r = ic_faces.edit_face(dev["host"], user, pwd, face_id, name, photo_bytes=photo_bytes, **kw)
        self.store.log("info", "intercom", f"смена фото лица id={face_id} @ {dev_id}: {r.get('ok')}")
        return dict(r)

    def faces_remove(self, dev_id: str, face_id: str) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        r = ic_faces.remove_face(dev["host"], user, pwd, face_id)
        self.store.log("info", "intercom", f"удаление лица id={face_id} @ {dev_id}: {r.get('ok')}")
        return dict(r)

    def faces_remove_by_name(self, query: str) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        q = (query or "").strip().lower()
        if not q or len(q) < 3:
            return {"ok": False, "error": "запрос слишком короткий (минимум 3 символа)"}
        removed = 0
        details = []
        for dev in ic_devices.all_devices():
            user, pwd = ic_devices.creds(dev)
            faces = ic_faces.list_faces(dev["host"], user, pwd)
            for f in faces:
                name = (f.get("name") or "").lower()
                if q in name:
                    fid = str(f.get("id") or "")
                    if fid:
                        r = ic_faces.remove_face(dev["host"], user, pwd, fid)
                        if r.get("ok"):
                            removed += 1
                            details.append({"dev": dev["id"], "name": f.get("name"), "id": fid})
        self.store.log("info", "intercom", f"удаление лиц по имени '{query}': удалено {removed}")
        return {"ok": True, "removed": removed, "details": details}

    # ---------- метки Mifare панелей (Настройки → Метки Mifare → Основные) ----------
    def mifare_collect(self, dev_id: str = "") -> dict[str, Any]:
        """Читает метки с панелей (одной или всех). UID/Cipher в лог не пишем.

        У каждой панели есть признак ok: при недоступной панели ok=False, метки не
        читаются — сохранять такой результат в БД нельзя (затрёт резерв ключей).
        """
        if not INTERCOM_OK or ic_mifare is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен", "items": []}
        if not self.enabled:
            return {"ok": False, "error": "чтение меток выключено в теневом стеке", "items": []}
        if dev_id:
            dev = ic_devices.by_id(dev_id)
            items = [ic_mifare.read_one(dev_id)] if dev else []
        else:
            items = ic_mifare.read_for_devices()
        read_ok = sum(1 for it in items if it.get("ok"))
        total_cards = sum(int(it.get("count") or 0) for it in items)
        self.store.log("info", "intercom",
                       f"сбор меток Mifare: панелей {read_ok}/{len(items)}, меток {total_cards}")
        return {"ok": len(items) > 0 and read_ok > 0, "total": len(items),
                "read_ok": read_ok, "cards": total_cards,
                "errors": len(items) - read_ok, "items": items}

    def mifare_save(self, items: list[dict[str, Any]], updated_by: str = "") -> dict[str, Any]:
        """Сохраняет прочитанные метки в БД панели (без записи в устройства).

        Панели с ok=False (не ответили на чтение) пропускаются: их прежняя запись в БД
        остаётся нетронутой — иначе пустой список стёр бы сохранённый резерв ключей.
        """
        if not INTERCOM_OK or ic_mifare is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        saved = 0
        skipped = 0
        for it in items or []:
            if not it.get("ok", True):
                skipped += 1
                continue
            panel_id = str(it.get("panel_id") or it.get("id") or "")
            cards = it.get("cards") or []
            if not panel_id:
                continue
            self.store.upsert_mifare_cards(
                panel_id=panel_id, site=str(it.get("site") or ""),
                entrance=str(it.get("entrance") or ""), host=str(it.get("host") or ""),
                cards=cards, source=str(it.get("source") or "panel"), updated_by=updated_by,
            )
            saved += 1
        # Убираем записи панелей с прежними адресами (после смены IP по DHCP), чтобы
        # в списке не оставались дубли с 0 меток. Только для успешно прочитанных панелей.
        keep = [str(it.get("panel_id") or it.get("id") or "") for it in (items or [])
                if it.get("ok", True)]
        if any(keep) and hasattr(self.store, "prune_mifare_cards"):
            removed = self.store.prune_mifare_cards(keep)
            if removed:
                self.store.log("info", "intercom",
                               f"метки Mifare: удалены устаревшие записи панелей: {removed}")
        self.store.log("info", "intercom",
                       f"метки Mifare сохранены в БД: {saved} панелей" +
                       (f", пропущено (нет связи): {skipped}" if skipped else ""))
        return {"ok": True, "saved": saved, "skipped": skipped}

    def mifare_list(self) -> list[dict[str, Any]]:
        return self.store.list_mifare_cards()

    def mifare_scan(self, panel_id: str, on: bool) -> dict[str, Any]:
        """Включает/выключает режим чтения ключей на панели (кнопка «Сканировать»).

        В этом режиме панель записывает поднесённый ключ (по одному за включение).
        """
        if not INTERCOM_OK or ic_mifare is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        if not self.enabled:
            return {"ok": False, "error": "запись ключей выключена в теневом стеке"}
        dev = ic_devices.by_id(panel_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        r = ic_mifare.scan_set(dev["host"], user, pwd, on)
        self.store.log("info", "intercom", f"режим сканирования @ {panel_id}: {'on' if on else 'off'} ({r.get('ok')})")
        return r

    def mifare_scan_status(self, panel_id: str) -> dict[str, Any]:
        """Состояние режима чтения и число меток — для отслеживания новой записи."""
        if not INTERCOM_OK or ic_mifare is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        if not self.enabled:
            return {"ok": False, "error": "запись ключей выключена в теневом стеке"}
        dev = ic_devices.by_id(panel_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        return ic_mifare.scan_status(dev["host"], user, pwd)

    # ---------- события домофонии (сводная лента логов со всех панелей) ----------
    def events_collect(self, dev_id: str = "") -> dict[str, Any]:
        """Собирает логи панелей (одной или всех) и сохраняет события в БД."""
        if not INTERCOM_OK or ic_logs is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен", "items": []}
        if not self.enabled:
            return {"ok": False, "error": "сбор событий выключен", "items": []}
        devs = [ic_devices.by_id(dev_id)] if dev_id else ic_devices.all_devices()
        events: list[dict[str, Any]] = []
        panels_ok = 0
        for d in devs:
            if not d:
                continue
            user, pwd = ic_devices.creds(d)
            rows = ic_logs.read_device_log(d, skip_sip=False, skip_own=True)
            if rows:
                panels_ok += 1
            pid = d.get("id") or ic_devices.device_id(d)
            for r in rows:
                events.append({
                    "panel_id": pid, "site": d.get("site", ""), "entrance": d.get("entrance", ""),
                    "host": d.get("host", ""), "ts": r.get("ts", ""), "level": r.get("level", ""),
                    "category": r.get("category", "other"), "text": r.get("text", ""),
                })
        added = self.store.upsert_ic_events(events) if hasattr(self.store, "upsert_ic_events") else 0
        self.store.log("info", "intercom",
                       f"сбор событий: панелей {panels_ok}/{len(devs)}, событий {len(events)}, новых {added}")
        return {"ok": True, "panels": len(devs), "panels_ok": panels_ok,
                "events": len(events), "added": added}

    def events_list(self, **filters: Any) -> dict[str, Any]:
        """Список событий из БД с фильтрами + KPI."""
        if not INTERCOM_OK:
            return {"ok": False, "error": "модуль домофонии недоступен", "items": []}
        items = self.store.list_ic_events(**filters) if hasattr(self.store, "list_ic_events") else []
        counts = self.store.count_ic_events() if hasattr(self.store, "count_ic_events") else {}
        return {"ok": True, "items": items, "counts": counts}

    def events_csv(self, **filters: Any) -> str:
        """CSV событий с учётом фильтров (для выгрузки)."""
        items = self.store.list_ic_events(**{**filters, "limit": 20000}) if hasattr(self.store, "list_ic_events") else []
        head = ["ts", "site", "entrance", "host", "level", "category", "text", "ack"]
        lines = ["\t".join(head)]
        for e in items:
            lines.append("\t".join(str(e.get(k, "")).replace("\t", " ") for k in head))
        return "\n".join(lines) + "\n"

    def events_ack(self, ids: list[int], who: str = "") -> dict[str, Any]:
        """Подтверждает события по id."""
        n = self.store.ack_ic_events(ids, who) if hasattr(self.store, "ack_ic_events") else 0
        return {"ok": True, "acked": n}

    # ---------- время панелей (диагностика и синхронизация) ----------
    def panels_time(self, dev_id: str = "") -> dict[str, Any]:
        """Читает время панелей и показывает расхождение с нашим (секунды).

        Наше время берётся по Екатеринбургу (UTC+5) — панели живут в местном времени.
        """
        if not INTERCOM_OK or ic_logs is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен", "items": []}
        now_local = datetime.datetime.now(datetime.UTC).replace(tzinfo=None) + datetime.timedelta(hours=5)
        devs = [ic_devices.by_id(dev_id)] if dev_id else ic_devices.all_devices()
        items: list[dict[str, Any]] = []
        for d in devs:
            if not d:
                continue
            user, pwd = ic_devices.creds(d)
            t = ic_logs.read_panel_time(d["host"], user, pwd)
            item = {"id": d.get("id"), "site": d.get("site"), "entrance": d.get("entrance"),
                    "host": d.get("host"), "ok": bool(t.get("ok"))}
            if t.get("ok"):
                try:
                    pt = datetime.datetime(int(t["year"]), int(t["month"]), int(t["day"]),
                                           int(t["hour"]), int(t["minute"]), int(t["second"]))
                    item["panel_time"] = pt.isoformat(sep=" ", timespec="seconds")
                    item["diff_seconds"] = int((pt - now_local).total_seconds())
                    item["ntp"] = t.get("ntpEnable", "")
                    item["tz"] = t.get("timezone", "")
                except Exception:  # noqa: BLE001
                    item["ok"] = False
            items.append(item)
        bad = [x for x in items if x.get("ok") and abs(int(x.get("diff_seconds") or 0)) > 60]
        return {"ok": True, "our_time": now_local.isoformat(sep=" ", timespec="seconds"),
                "items": items, "total": len(items), "bad": len(bad)}

    def panels_time_sync(self, dev_id: str = "") -> dict[str, Any]:
        """Устанавливает на панелях наше текущее время (Екб). Пишет в реальные панели.

        Важно: пишем с timezone=Екб (PANEL_TZ_EKB) и включаем NTP — иначе панель с
        timezone=21, синхронизируясь по NTP, уходит на московское время (-2ч).
        Результат подтверждаем повторным чтением (diff после записи).
        """
        if not self.is_enabled():
            return {"ok": False, "error": "запись выключена: домофония выключена"}
        if not INTERCOM_OK or ic_logs is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        now = datetime.datetime.now(datetime.UTC).replace(tzinfo=None) + datetime.timedelta(hours=5)
        devs = [ic_devices.by_id(dev_id)] if dev_id else ic_devices.all_devices()
        done = fail = 0
        results = []
        for d in devs:
            if not d:
                continue
            user, pwd = ic_devices.creds(d)
            r = ic_logs.set_panel_time(d["host"], user, pwd, year=now.year, month=now.month,
                                       day=now.day, hour=now.hour, minute=now.minute, second=now.second,
                                       timezone=ic_logs.PANEL_TZ_EKB, enable_ntp=True)
            after = ic_logs.read_panel_time(d["host"], user, pwd)
            diff = None
            if after.get("ok"):
                try:
                    pt = datetime.datetime(int(after["year"]), int(after["month"]), int(after["day"]),
                                           int(after["hour"]), int(after["minute"]), int(after["second"]))
                    diff = int((pt - now).total_seconds())
                except Exception:  # noqa: BLE001
                    diff = None
            ok = bool(r.get("ok")) and (diff is None or abs(diff) <= 5)
            results.append({"id": d.get("id"), "site": d.get("site"), "entrance": d.get("entrance"),
                            "host": d.get("host"), "ok": ok, "diff_seconds": diff})
            if ok:
                done += 1
            else:
                fail += 1
        self.store.log("info", "intercom", f"синхронизация времени панелей: успешно {done}/{done + fail}")
        return {"ok": True, "done": done, "fail": fail, "results": results}

    def mifare_export_csv(self, panel_id: str) -> dict[str, Any]:
        """Экспорт CSV меток из панели (чтение)."""
        if not INTERCOM_OK or ic_mifare is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        if not self.enabled:
            return {"ok": False, "error": "экспорт меток выключен в теневом стеке"}
        dev = ic_devices.by_id(panel_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        r = ic_mifare.export_csv(dev["host"], user, pwd)
        self.store.log("info", "intercom", f"экспорт меток @ {panel_id}: {r.get('ok')}")
        return r

    def mifare_import_csv(self, panel_id: str, csv_bytes: bytes, filename: str = "dks_mifare.csv") -> dict[str, Any]:
        """Импорт CSV меток в панель (запись). Только по явному действию."""
        if not INTERCOM_OK or ic_mifare is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        if not self.enabled:
            return {"ok": False, "error": "запись заблокирована: домофония выключена в теневом стеке"}
        dev = ic_devices.by_id(panel_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        r = ic_mifare.import_csv(dev["host"], user, pwd, csv_bytes, filename)
        self.store.log("info", "intercom", f"импорт меток @ {panel_id}: {r.get('ok')}")
        return r

    # ---------- сервисные коды панелей (Настройки → Домофон → Сервисные коды) ----------
    def service_codes_collect(self, dev_id: str = "") -> dict[str, Any]:
        """Читает сервисные коды с панелей (одной или всех). Секреты в лог не пишем."""
        if not INTERCOM_OK or ic_srvcodes is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен", "items": []}
        if not self.enabled:
            return {"ok": False, "error": "чтение сервисных кодов выключено в теневом стеке", "items": []}
        if dev_id:
            dev = ic_devices.by_id(dev_id)
            items = [ic_srvcodes.read_one(dev_id)] if dev else []
        else:
            items = ic_srvcodes.read_for_devices()
        ok_count = sum(1 for it in items if it.get("ok"))
        self.store.log("info", "intercom", f"сбор сервисных кодов: {ok_count}/{len(items)} панелей")
        return {"ok": True, "total": len(items), "collected": ok_count, "items": items}

    def service_codes_save(self, items: list[dict[str, Any]], updated_by: str = "") -> dict[str, Any]:
        """Сохраняет прочитанные коды в БД панели (без записи в сами устройства)."""
        if not INTERCOM_OK or ic_srvcodes is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        saved = 0
        for it in items or []:
            panel_id = str(it.get("panel_id") or it.get("id") or "")
            codes = it.get("codes") or {}
            if not panel_id or not codes:
                continue
            self.store.upsert_service_codes(
                panel_id=panel_id, site=str(it.get("site") or ""),
                entrance=str(it.get("entrance") or ""), host=str(it.get("host") or ""),
                codes=codes, source=str(it.get("source") or "panel"), updated_by=updated_by,
            )
            saved += 1
        self.store.log("info", "intercom", f"сервисные коды сохранены в БД: {saved} панелей")
        return {"ok": True, "saved": saved}

    def service_codes_list(self) -> list[dict[str, Any]]:
        return self.store.list_service_codes()

    def service_codes_generate(self, dev_id: str = "", updated_by: str = "") -> dict[str, Any]:
        """Генерирует новые Code/Password для 7 операций и сохраняет в БД.

        dev_id задан — одна панель; пусто — все панели из справочника.
        В саму панель НЕ пишет (запись — service_codes_write / service_codes_write_many).
        """
        if not INTERCOM_OK or ic_srvcodes is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен", "items": []}
        devs = ic_devices.all_devices()
        if dev_id:
            devs = [d for d in devs if d.get("id") == dev_id]
        if not devs:
            return {"ok": False, "error": "панель не найдена", "items": []}
        items = []
        for dev in devs:
            cur = self.store.get_service_codes(dev["id"])
            codes = ic_srvcodes.generate_codes((cur or {}).get("codes"))
            self.store.upsert_service_codes(
                panel_id=dev["id"], site=str(dev.get("site") or ""),
                entrance=str(dev.get("entrance") or ""), host=str(dev.get("host") or ""),
                codes=codes, source="manual", updated_by=updated_by,
            )
            items.append({"panel_id": dev["id"], "site": dev.get("site"),
                          "entrance": dev.get("entrance"), "host": dev.get("host"), "codes": codes})
        self.store.log("info", "intercom",
                       f"генерация сервисных кодов: {len(items)} панелей ({'одна' if dev_id else 'все'})")
        return {"ok": True, "total": len(items), "items": items}

    def service_codes_write_many(self, panel_ids: list[str] | None = None,
                                 updated_by: str = "") -> dict[str, Any]:
        """Пишет сохранённые в БД коды в панели (по списку id или во все, где есть запись)."""
        if not INTERCOM_OK or ic_srvcodes is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        if not self.enabled:
            return {"ok": False, "error": "запись заблокирована: домофония выключена в теневом стеке"}
        rows = self.store.list_service_codes()
        if panel_ids:
            want = set(panel_ids)
            rows = [r for r in rows if r.get("panel_id") in want]
        ok = 0
        details = []
        for r in rows:
            res = self.service_codes_write(r["panel_id"], r.get("codes") or {})
            if res.get("ok"):
                ok += 1
            details.append({"panel_id": r.get("panel_id"), "site": r.get("site"),
                            "ok": res.get("ok"), "error": res.get("error", "")})
        self.store.log("info", "intercom", f"запись сервисных кодов в панели: {ok}/{len(rows)}")
        return {"ok": True, "written": ok, "total": len(rows), "details": details}

    def service_codes_write(self, panel_id: str, codes: dict[str, Any]) -> dict[str, Any]:
        """Пишет коды напрямую в панель (action=set). Только по явному действию."""
        if not INTERCOM_OK or ic_srvcodes is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        if not self.enabled:
            return {"ok": False, "error": "запись заблокирована: домофония выключена в теневом стеке"}
        dev = ic_devices.by_id(panel_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        r = ic_srvcodes.write_service_codes(dev["host"], user, pwd, codes)
        # успешная запись — обновим и сохранённую копию в БД
        if r.get("ok"):
            self.store.upsert_service_codes(
                panel_id=panel_id, site=str(dev.get("site") or ""),
                entrance=str(dev.get("entrance") or ""), host=str(dev.get("host") or ""),
                codes=codes, source="manual", updated_by="",
            )
        self.store.log("info", "intercom", f"запись сервисных кодов @ {panel_id}: {r.get('ok')}")
        return r

    def faces_report(self, dev_id: str, with_photos: bool = True) -> str:
        if not INTERCOM_OK or ic_devices is None:
            return "<html><body><h2>Модуль домофонии недоступен</h2></body></html>"
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return "<html><body><h2>Панель не найдена</h2></body></html>"
        if not self.enabled:
            return "<html><body><h2>Просмотр отчёта по лицам выключен в теневом стеке</h2></body></html>"
        user, pwd = ic_devices.creds(dev)
        rows = ic_faces.list_faces(dev["host"], user, pwd)

        def esc(s: str) -> str:
            return str(s or "").replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")

        ts = datetime.datetime.now().strftime("%d.%m.%Y %H:%M")
        parts = [
            "<!DOCTYPE html><html lang='ru'><head><meta charset='utf-8'>",
            f"<title>Лица: {esc(dev['site'])} — {esc(dev['entrance'])}</title>",
            "<style>body{font-family:Segoe UI,Arial,sans-serif;margin:24px;color:#111}",
            "h1{font-size:20px} table{border-collapse:collapse;width:100%}",
            "th,td{border:1px solid #ccc;padding:6px 8px;font-size:13px;text-align:left;vertical-align:middle}",
            "th{background:#f2f4f7} img{width:64px;height:64px;object-fit:cover;border-radius:4px}",
            ".mut{color:#666}@media print{img{width:52px;height:52px}}</style></head><body>",
            "<h1>Список лиц домофона</h1>",
            f"<p><b>Объект:</b> {esc(dev['site'])}<br><b>Подъезд:</b> {esc(dev['entrance'])}"
            f"<br><b>IP:</b> {esc(dev['host'])}<br><b>Всего лиц:</b> {len(rows)}"
            f"<br><span class='mut'>Отчёт сформирован: {ts}</span></p>",
            "<table><thead><tr><th style='width:76px'>Фото</th><th style='width:60px'>ID</th>"
            "<th>ФИО</th><th>Телефон</th><th>Адрес</th><th>Регистрация</th></tr></thead><tbody>",
        ]
        for f in rows:
            img_tag = "<span class='mut'>—</span>"
            if with_photos and f.get("id"):
                img_tag = f"<img src='/api/v1/intercom/face-photo?id={dev_id}&face_id={f['id']}' alt='photo'>"
            parts.append(
                f"<tr><td>{img_tag}</td><td>{esc(f.get('id',''))}</td>"
                f"<td>{esc(f.get('name',''))}</td><td>{esc(f.get('phone',''))}</td>"
                f"<td>{esc(f.get('address',''))}</td><td>{esc(f.get('reg_time',''))}</td></tr>"
            )
        parts.append("</tbody></table></body></html>")
        return "".join(parts)

    def faces_report_index(self) -> str:
        if not INTERCOM_OK or ic_devices is None:
            return "<html><body><h2>Модуль домофонии недоступен</h2></body></html>"
        devs = ic_devices.all_devices()
        parts = [
            "<!DOCTYPE html><html lang='ru'><head><meta charset='utf-8'>",
            "<title>Отчёты по лицам домофонов</title>",
            "<style>body{font-family:Segoe UI,Arial,sans-serif;margin:24px;color:#111}ul{line-height:1.8}</style></head><body>",
            "<h1>Отчёты по лицам домофонов</h1><ul>",
        ]
        for d in devs:
            parts.append(
                f"<li><a href='/api/v1/intercom/faces-report?id={d['id']}'>{d['site']} — {d['entrance']}</a> "
                f"(<a href='/api/v1/intercom/faces-report?id={d['id']}&download=1'>скачать HTML</a>)</li>"
            )
        parts.append("</ul></body></html>")
        return "".join(parts)

    def ic_engine(self) -> Any:
        if not self.is_enabled():
            return None
        if self._ic_engine is None:
            try:
                dry = self.store.get_setting("ic_autoadd_dry_run", "1") == "1"
                iv = int(self.store.get_setting("ic_autoadd_interval", "300"))
                self._ic_engine = ic_autoadd.IntercomAutoAdd(self.store, dry_run=dry, interval=iv)
            except Exception as exc:
                self.store.log("error", "intercom", f"движок лиц не запущен: {exc}")
                return None
        return self._ic_engine

    def ic_state(self) -> dict[str, Any]:
        if not INTERCOM_OK:
            return {
                "running": False,
                "dry_run": True,
                "interval": 300,
                "halt": None,
                "counts": {},
                "disabled": True,
            }
        counts = self.store.count_ic_deals() if hasattr(self.store, "count_ic_deals") else {}
        if not self.enabled:
            return {
                "running": False,
                "dry_run": True,
                "interval": 300,
                "halt": None,
                "counts": counts,
                "disabled": True,
            }
        eng = self._ic_engine
        running = bool(eng and eng.is_running())
        return {
            "running": running,
            "dry_run": self.store.get_setting("ic_autoadd_dry_run", "1") == "1",
            "interval": int(self.store.get_setting("ic_autoadd_interval", "300")),
            "halt": self.store.halt_info(),
            "counts": counts,
            "disabled": False,
        }

    def ic_deals(self, limit: int = 300) -> list[dict[str, Any]]:
        if not INTERCOM_OK:
            return []
        return self.store.list_ic_deals(limit)

    def ic_run_once(self, live: bool = False, limit: int = 20) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        eng = self.ic_engine()
        if not eng:
            return {"ok": False, "error": "движок недоступен"}
        eng.dry_run = not live
        self.store.set_setting("ic_autoadd_dry_run", "0" if live else "1")
        res = eng.run_once(limit=limit)
        res["ok"] = True
        return dict(res)

    def ic_set(self, action: str, dry_run: bool | None = None, interval: int | None = None) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        eng = self.ic_engine()
        if not eng:
            return {"ok": False, "error": "движок недоступен"}
        if dry_run is not None:
            eng.dry_run = dry_run
            self.store.set_setting("ic_autoadd_dry_run", "1" if dry_run else "0")
        if interval is not None:
            eng.interval = max(30, interval)
            self.store.set_setting("ic_autoadd_interval", str(eng.interval))
        if action == "start":
            eng.start()
        elif action == "stop":
            eng.pause("через панель")
        return self.ic_state()

    # ---------- проведение заявок по кодам КТО-ТАМ (движок codeadd) ----------
    def ic_code_engine(self) -> Any:
        if not self.is_enabled() or ic_codeadd is None:
            return None
        if self._ic_code_engine is None:
            try:
                dry = self.store.get_setting("ic_code_autoadd_dry_run", "1") == "1"
                iv = int(self.store.get_setting("ic_code_autoadd_interval", "300"))
                self._ic_code_engine = ic_codeadd.IntercomCodeAdd(
                    self.store, ktotam=self._ktotam, dry_run=dry, interval=iv)
            except Exception as exc:  # noqa: BLE001
                self.store.log("error", "intercom", f"движок кодов не запущен: {exc}")
                return None
        return self._ic_code_engine

    def ic_code_state(self) -> dict[str, Any]:
        counts = self.store.count_ic_deals() if hasattr(self.store, "count_ic_deals") else {}
        if not INTERCOM_OK or not self.enabled:
            return {"running": False, "dry_run": True, "interval": 300,
                    "available": self.ktotam_available(), "counts": counts, "disabled": True}
        eng = self._ic_code_engine
        return {
            "running": bool(eng and eng.is_running()),
            "dry_run": self.store.get_setting("ic_code_autoadd_dry_run", "1") == "1",
            "interval": int(self.store.get_setting("ic_code_autoadd_interval", "300")),
            "available": self.ktotam_available(),
            "halt": self.store.halt_info(),
            "counts": counts,
            "disabled": False,
        }

    def ic_code_run_once(self, live: bool = False, limit: int = 20) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        if not self.ktotam_available():
            return {"ok": False, "error": "КТО-ТАМ не настроен (нет логина/пароля)"}
        eng = self.ic_code_engine()
        if not eng:
            return {"ok": False, "error": "движок недоступен"}
        eng.dry_run = not live
        self.store.set_setting("ic_code_autoadd_dry_run", "0" if live else "1")
        res = eng.run_once(limit=limit)
        res["ok"] = True
        return dict(res)

    def ic_code_set(self, action: str, dry_run: bool | None = None,
                    interval: int | None = None) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        eng = self.ic_code_engine()
        if not eng:
            return {"ok": False, "error": "движок недоступен (проверьте КТО-ТАМ)"}
        if dry_run is not None:
            eng.dry_run = dry_run
            self.store.set_setting("ic_code_autoadd_dry_run", "1" if dry_run else "0")
        if interval is not None:
            eng.interval = max(30, interval)
            self.store.set_setting("ic_code_autoadd_interval", str(eng.interval))
        if action == "start":
            eng.start()
        elif action == "stop":
            eng.pause("через панель")
        return self.ic_code_state()