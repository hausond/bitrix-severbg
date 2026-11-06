"""Учётные записи пользователей панели: регистрация, вход через таблицу users, защита от перебора (10.12b).

Решения — docs/adr/0002-pc-admin.md, вопрос 3:
- встроенные admin, operator и pc_admin остаются в окружении и проверяются раньше таблицы;
- ФИО — ПДн: живёт только в таблице users и в списке для встроенного администратора. Ни одно сообщение
  об ошибке, запись журнала или аудита в этом модуле не содержит ФИО и пароль;
- ограничения (регистрации с одного IP, неудачные входы по паре «логин, IP») держатся в памяти процесса
  и сбрасываются при перезапуске панели.
"""

from __future__ import annotations

import hmac
import re
import threading
import time
from collections.abc import Callable
from dataclasses import dataclass
from typing import Literal

from panel.api.errors import APIProblem
from panel.auth import AuthManager, UserSession, hash_password, verify_password
from panel.store import Store, UserExistsError

ROLES = ("admin", "operator", "pc_admin")

FULL_NAME_MIN, FULL_NAME_MAX = 5, 120
FULL_NAME_MIN_LETTERS = 3
LOGIN_MIN, LOGIN_MAX = 3, 32
PASSWORD_MIN, PASSWORD_MAX = 10, 128
_LOGIN_RE = re.compile(r"^[A-Za-z0-9_.-]+$")
_NAME_EXTRA = frozenset(" -.'’")  # пробел, дефис, точка, апостроф (прямой и типографский)

SERVICE_LOGIN = "gateway_service"  # логин Bearer-сессии межсервисных вызовов
REGISTER_PER_HOUR = 5
MAX_PENDING = 50
LOGIN_FAILURES = 5
LOGIN_LOCK_SECONDS = 15 * 60
_THROTTLE_MAX_KEYS = 10_000

REGISTERED_MESSAGE = "Заявка отправлена, доступ даст администратор"

_dummy_hash: str | None = None


def _dummy() -> str:
    """Хэш-пустышка: для неизвестного логина пароль сверяется с ним, и время ответа не выдаёт, что логина нет."""
    global _dummy_hash
    if _dummy_hash is None:
        _dummy_hash = hash_password("пустышка-для-выравнивания-времени")
    return _dummy_hash


def normalize_full_name(raw: str) -> str:
    """Схлопывает пробелы по краям и внутри: «  Иванов   Иван » → «Иванов Иван»."""
    return " ".join(raw.split())


def full_name_key(name: str) -> str:
    """Ключ уникальности ФИО: без регистра и лишних пробелов."""
    return normalize_full_name(name).casefold()


def _bad(detail: str) -> APIProblem:
    return APIProblem(400, "validation_failed", "Ошибка валидации", detail)


def check_full_name(raw: str) -> str:
    """Возвращает нормализованное ФИО или бросает 400. В тексте ошибки значения нет."""
    name = normalize_full_name(raw)
    if not FULL_NAME_MIN <= len(name) <= FULL_NAME_MAX:
        raise _bad(f"ФИО: от {FULL_NAME_MIN} до {FULL_NAME_MAX} символов")
    if not all(ch.isalpha() or ch in _NAME_EXTRA for ch in name) or not name[0].isalpha():
        raise _bad("ФИО: допустимы только буквы, пробел, дефис, точка и апостроф")
    if sum(1 for ch in name if ch.isalpha()) < FULL_NAME_MIN_LETTERS:
        raise _bad("ФИО: слишком мало букв")
    return name


def check_login(raw: str) -> str:
    """Возвращает логин в нижнем регистре или бросает 400."""
    login = raw.strip()
    if not LOGIN_MIN <= len(login) <= LOGIN_MAX or not _LOGIN_RE.match(login):
        raise _bad(f"Логин: от {LOGIN_MIN} до {LOGIN_MAX} символов, допустимы латинские буквы, цифры, «_», «.» и «-»")
    return login.lower()


def check_password(raw: str, login: str) -> str:
    if not PASSWORD_MIN <= len(raw) <= PASSWORD_MAX:
        raise _bad(f"Пароль: от {PASSWORD_MIN} до {PASSWORD_MAX} символов")
    if raw != raw.strip():
        raise _bad("Пароль не должен начинаться или заканчиваться пробелом")
    if raw.casefold() == login.casefold():
        raise _bad("Пароль не должен совпадать с логином")
    return raw


class SlidingWindow:
    """Не более `limit` событий на ключ за `period` секунд; события считаются при успешном `hit`."""

    def __init__(self, limit: int, period: float, clock: Callable[[], float] = time.monotonic) -> None:
        self.limit = limit
        self.period = period
        self.clock = clock
        self._lock = threading.Lock()
        self._events: dict[str, list[float]] = {}

    def hit(self, key: str) -> int:
        """Записывает событие. Возвращает 0 или — если лимит исчерпан — сколько секунд ждать (событие не пишется)."""
        with self._lock:
            now = self.clock()
            recent = [t for t in self._events.get(key, []) if now - t < self.period]
            if len(recent) >= self.limit:
                self._events[key] = recent
                return max(1, int(self.period - (now - recent[0])) + 1)
            recent.append(now)
            self._events[key] = recent
            if len(self._events) > _THROTTLE_MAX_KEYS:
                self._events = {k: v for k, v in self._events.items() if v and now - v[-1] < self.period}
            return 0


@dataclass
class _Attempts:
    fails: int = 0
    locked_until: float = 0.0
    last: float = 0.0


class LoginThrottle:
    """Блокировка перебора: `limit` неудач подряд для пары (логин, IP) → отказ на `lock_seconds`."""

    def __init__(self, limit: int, lock_seconds: float, clock: Callable[[], float] = time.monotonic) -> None:
        self.limit = limit
        self.lock_seconds = lock_seconds
        self.clock = clock
        self._lock = threading.Lock()
        self._state: dict[tuple[str, str], _Attempts] = {}

    @staticmethod
    def key(login: str, ip: str) -> tuple[str, str]:
        return login.strip().lower()[:64], ip

    def locked_for(self, key: tuple[str, str]) -> int:
        """Сколько секунд вход ещё закрыт (0 — открыт)."""
        with self._lock:
            st = self._state.get(key)
            if st is None:
                return 0
            now = self.clock()
            if st.locked_until > now:
                return int(st.locked_until - now) + 1
            if st.locked_until:  # срок блокировки вышел — счёт неудач начинается заново
                del self._state[key]
            return 0

    def fail(self, key: tuple[str, str]) -> bool:
        """Записывает неудачу. True — именно эта неудача включила блокировку."""
        with self._lock:
            now = self.clock()
            st = self._state.setdefault(key, _Attempts())
            st.fails += 1
            st.last = now
            locked = False
            if st.fails >= self.limit:
                st.locked_until = now + self.lock_seconds
                locked = True
            if len(self._state) > _THROTTLE_MAX_KEYS:
                horizon = now - self.lock_seconds
                self._state = {k: v for k, v in self._state.items() if v.locked_until > now or v.last > horizon}
            return locked

    def reset(self, key: tuple[str, str]) -> None:
        with self._lock:
            self._state.pop(key, None)


LoginStatus = Literal["ok", "bad_credentials", "pending", "disabled", "blocked"]


@dataclass(frozen=True)
class LoginResult:
    status: LoginStatus
    user_login: str = ""
    role: str = ""
    retry_after: int = 0
    newly_blocked: bool = False


class AccountService:
    """Регистрация, вход и проверка права управлять учётными записями."""

    def __init__(self, store: Store, auth: AuthManager, clock: Callable[[], float] = time.monotonic) -> None:
        self.store = store
        self.auth = auth
        self.registrations = SlidingWindow(REGISTER_PER_HOUR, 3600, clock)
        self.throttle = LoginThrottle(LOGIN_FAILURES, LOGIN_LOCK_SECONDS, clock)

    # ---------- логины, которые занимать нельзя ----------
    def reserved_logins(self) -> set[str]:
        a = self.auth
        return {s.strip().lower() for s in (a.admin_login, a.operator_login, a.pc_admin_login, SERVICE_LOGIN) if s}

    # ---------- регистрация ----------
    def register(self, full_name: str, login: str, password: str, ip: str) -> tuple[int, str]:
        """Создаёт учётную запись без роли. Возвращает (id, логин). Блокирующая (PBKDF2): звать из пула потоков."""
        name = check_full_name(full_name)
        login_key = check_login(login)
        check_password(password, login_key)

        wait = self.registrations.hit(ip)
        if wait:
            raise APIProblem(
                429,
                "rate_limited",
                "Слишком много регистраций",
                "С этого адреса можно отправить не более 5 заявок в час. Повторите позже",
                headers={"Retry-After": str(wait)},
            )
        if self.store.count_pending_users() >= MAX_PENDING:
            raise APIProblem(
                409,
                "conflict",
                "Приём заявок приостановлен",
                "Накопилось слишком много заявок, ожидающих назначения роли. Обратитесь к администратору",
            )
        if login_key in self.reserved_logins() or self.store.login_taken(login_key):
            raise _taken("login")
        key = full_name_key(name)
        if self.store.full_name_taken(key):
            raise _taken("full_name")
        try:
            user_id = self.store.create_user(name, key, login_key, hash_password(password))
        except UserExistsError as exc:  # гонка двух одинаковых заявок
            raise _taken(exc.field) from None
        return user_id, login_key

    # ---------- вход ----------
    def authenticate(self, login: str, password: str, ip: str) -> LoginResult:
        """Проверяет вход: встроенные учётные записи, затем таблица users. Блокирующая (PBKDF2)."""
        login = login.strip()
        key = self.throttle.key(login, ip)
        wait = self.throttle.locked_for(key)
        if wait:
            return LoginResult("blocked", retry_after=wait)

        builtin = self.auth.authenticate_credentials(login, password)
        if builtin:
            self.throttle.reset(key)
            return LoginResult("ok", user_login=builtin[0], role=builtin[1])

        if login.lower() in self.reserved_logins():
            # Логин встроенной учётной записи в таблице искать нельзя: иначе одноимённый пользователь
            # получил бы сессию встроенного администратора.
            return self._failed(key)

        row = self.store.get_user_by_login(login.lower()) if login and password else None
        stored = row["password_hash"] if row else _dummy()
        matches = verify_password(password, stored) if password else False
        if not row or not matches:
            return self._failed(key)
        self.throttle.reset(key)
        if row["disabled"]:
            return LoginResult("disabled", user_login=row["login"])
        if not row["role"]:
            return LoginResult("pending", user_login=row["login"])
        return LoginResult("ok", user_login=row["login"], role=row["role"])

    def _failed(self, key: tuple[str, str]) -> LoginResult:
        return LoginResult("bad_credentials", newly_blocked=self.throttle.fail(key))

    # ---------- право управлять учётными записями ----------
    def can_manage_users(self, session: UserSession | None) -> bool:
        """Только встроенный администратор из окружения: не Bearer-служба и не admin из таблицы users."""
        if session is None or session.session_id == "bearer_service" or session.role != "admin":
            return False
        if not hmac.compare_digest(session.user_login.encode("utf-8"), self.auth.admin_login.encode("utf-8")):
            return False
        return self.store.get_user_by_login(session.user_login.lower()) is None


def _taken(field: str) -> APIProblem:
    if field == "login":
        return APIProblem(409, "conflict", "Логин занят", "Этот логин занят. Выберите другой")
    return APIProblem(
        409,
        "conflict",
        "ФИО уже зарегистрировано",
        "Заявка с таким ФИО уже есть. Если это вы, обратитесь к администратору",
    )
