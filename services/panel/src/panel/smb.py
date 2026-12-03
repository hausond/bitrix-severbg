"""smb.py — запись файлов в SMB-шару (сетевой ресурс Windows).

Используется для автобекапов домофонов Beward в шару вида
`\\\\11.100.0.250\\techSB\\BackUp\\beward_backup`: панель сама создаёт папку под
каждый домофон и кладёт туда файлы бэкапа.

Библиотека — `smbclient` (часть пакета `smbprotocol`, чистый Python). Только
запись/создание/список/удаление по указанному пути; параметры подключения
(сервер, ресурс, папка, пользователь, пароль, домен) — из окружения.

Безопасность: пароль шары нигде не логируется и не возвращается наружу; тексты
ошибок содержат только код/причину, без секретов.
"""

from __future__ import annotations

from typing import Any

# smbclient импортируется лениво: без зависимости (теневой стек, тесты) модуль
# остаётся импортируемым, а ошибка возникает только при фактическом обращении.
try:  # pragma: no cover - простой импорт
    import smbclient  # type: ignore[import-not-found]
    _SMB_IMPORT_ERROR = ""
except Exception as exc:  # noqa: BLE001
    smbclient = None  # type: ignore[assignment]
    _SMB_IMPORT_ERROR = f"библиотека smbclient недоступна: {exc}"


def available() -> bool:
    """Доступна ли библиотека SMB (smbclient из пакета smbprotocol)."""
    return smbclient is not None


class SmbError(Exception):
    """Ошибка обращения к шаре. Текст — без секретов."""


class SmbShare:
    """Доступ к одной папке на SMB-шаре (запись файлов и создание подпапок).

    Параметры:
      host     — сервер (IP или имя), например «11.100.0.250»;
      share    — имя общего ресурса, например «techSB»;
      base     — папка внутри ресурса, например «BackUp/beward_backup»;
      user     — учётная запись шары (пусто — без учётных данных);
      password — пароль;
      domain   — домен (необязательно).
    """

    def __init__(self, host: str, share: str, base: str = "", user: str = "",
                 password: str = "", domain: str = "", port: int = 445,
                 timeout: float = 30.0) -> None:
        self.host = (host or "").strip()
        self.share = (share or "").strip().strip("\\/")
        self.base = _norm_rel(base)
        self.user = (user or "").strip()
        self.password = password or ""
        self.domain = (domain or "").strip()
        self.port = int(port or 445)
        self.timeout = float(timeout or 30.0)

    # --- конфигурация ---

    def configured(self) -> bool:
        """Заданы ли сервер и ресурс (иначе выгрузка в шару невозможна)."""
        return bool(self.host and self.share)

    def _unc(self, *parts: str) -> str:
        """UNC-путь к объекту внутри папки: \\\\host\\share\\base\\parts..."""
        segs = [p.strip("\\/") for p in parts if p and p.strip("\\/")]
        rel = "/".join([self.base, *segs]) if self.base else "/".join(segs)
        rel = rel.replace("/", "\\")
        tail = ("\\" + rel) if rel else "\\"
        return f"\\\\{self.host}\\{self.share}{tail}"

    def register(self) -> None:
        """Регистрирует сеанс (идемпотентно) с таймаутом."""
        if smbclient is None:
            raise SmbError(_SMB_IMPORT_ERROR or "smbclient недоступен")
        if not self.configured():
            raise SmbError("шара не настроена: не заданы сервер или ресурс")
        try:
            smbclient.register_session(
                self.host, username=self.user or None, password=self.password or None,
                port=self.port, connection_timeout=self.timeout,
            )
        except Exception as exc:  # noqa: BLE001
            raise SmbError(f"не удалось подключиться к шаре {self.host}: {_short(exc)}") from None

    # --- операции ---

    def ensure_dir(self, *parts: str) -> str:
        """Создаёт папку (вместе с родительскими) внутри базы. Возвращает UNC-путь."""
        self.register()
        unc = self._unc(*parts)
        try:
            smbclient.makedirs(unc, exist_ok=True)
        except Exception as exc:  # noqa: BLE001
            raise SmbError(f"не удалось создать папку на шаре: {_short(exc)}") from None
        return unc

    def write_bytes(self, filename: str, data: bytes, *parts: str) -> str:
        """Создаёт папку (если нужно) и записывает файл. Возвращает UNC-путь файла."""
        self.ensure_dir(*parts)
        unc = self._unc(*parts, filename)
        try:
            with smbclient.open_file(unc, mode="wb") as fh:
                fh.write(data)
        except Exception as exc:  # noqa: BLE001
            raise SmbError(f"не удалось записать файл на шару: {_short(exc)}") from None
        return unc

    def list_files(self, *parts: str) -> list[dict[str, Any]]:
        """Список файлов в папке: имя, размер, mtime (секунды). Папки пропускаются."""
        self.register()
        unc = self._unc(*parts)
        out: list[dict[str, Any]] = []
        try:
            entries = smbclient.listdir(unc) if _exists_dir(unc) else []
        except Exception as exc:  # noqa: BLE001
            raise SmbError(f"не удалось прочитать папку на шаре: {_short(exc)}") from None
        for name in entries:
            try:
                st = smbclient.stat(self._unc(*parts, name))
            except Exception:  # noqa: BLE001
                continue
            if _is_dir(st):
                continue
            out.append({"file": name, "size": int(getattr(st, "st_size", 0) or 0),
                        "mtime": int(getattr(st, "st_mtime", 0) or 0)})
        return out

    def remove(self, filename: str, *parts: str) -> None:
        """Удаляет один файл внутри папки (для ротации старых копий)."""
        self.register()
        try:
            smbclient.remove(self._unc(*parts, filename))
        except Exception as exc:  # noqa: BLE001
            raise SmbError(f"не удалось удалить файл на шаре: {_short(exc)}") from None


def _norm_rel(path: str) -> str:
    """Нормализует относительный путь (слэши Windows и Unix → '/'), без '.' и '..'."""
    raw = (path or "").replace("\\", "/").strip().strip("/")
    parts = [p for p in raw.split("/") if p and p not in (".", "..")]
    return "/".join(parts)


def _is_dir(st: Any) -> bool:
    """Похоже ли на каталог (каталог имеет размер 0 и ненулевое st_mode)."""
    try:
        import stat as _stat
        return _stat.S_ISDIR(int(getattr(st, "st_mode", 0) or 0))
    except Exception:  # noqa: BLE001
        return False


def _exists_dir(unc: str) -> bool:
    try:
        return bool(smbclient.path.isdir(unc))
    except Exception:  # noqa: BLE001
        return False


def _short(exc: Exception) -> str:
    """Короткое описание ошибки без секретов (тип + сообщение, обрезано)."""
    text = str(exc).strip().replace("\n", " ")
    if len(text) > 200:
        text = text[:200] + "…"
    return f"{type(exc).__name__}: {text}" if text else type(exc).__name__


def split_account(value: str) -> tuple[str, str]:
    """Разбирает «DOMAIN\\user» или «user@domain» → (пользователь, домен)."""
    raw = (value or "").strip()
    if "\\" in raw:
        dom, _, usr = raw.partition("\\")
        return usr, dom
    if "@" in raw:
        usr, _, dom = raw.partition("@")
        return usr, dom
    return raw, ""
