"""test_accounts.py — регистрация, вход пользователей из таблицы, управление учётными записями (шаг 10.12b)."""

from __future__ import annotations

import logging
from collections.abc import Iterator
from pathlib import Path
from typing import Any

import httpx
import pytest
from fastapi.testclient import TestClient

import panel.auth
from panel.accounts import AccountService, check_full_name, check_login, check_password, full_name_key
from panel.adapters.parking import ParkingAdapter
from panel.adapters.pc_admin import PcAdminAdapter
from panel.adapters.video_source import VideoApiConfig, VideoApiSource
from panel.api.errors import APIProblem
from panel.auth import AuthManager, hash_password, verify_password
from panel.config import Settings
from panel.intercom_service import IntercomService
from panel.main import create_app
from panel.store.store import Store

ADMIN = ("testadmin", "example-admin-password")
OPERATOR = ("testoperator", "example-operator-password")
NAME = "Тестов Тест Тестович"
PWD = "example-long-password"
BEARER = "example-bearer-token"


class Clock:
    def __init__(self) -> None:
        self.now = 1000.0

    def __call__(self) -> float:
        return self.now


class Env:
    def __init__(self, client: TestClient, store: Store, auth: AuthManager, clock: Clock, db: Path) -> None:
        self.client = client
        self.store = store
        self.auth = auth
        self.clock = clock
        self.db = db

    def register(self, name: str = NAME, login: str = "test.user", password: str = PWD, **extra: Any) -> Any:
        return self.client.post(
            "/api/v1/auth/register", json={"full_name": name, "login": login, "password": password, **extra}
        )

    def login(self, login: str, password: str, client: TestClient | None = None) -> Any:
        return (client or self.client).post("/api/v1/auth/login", json={"login": login, "password": password})

    def new_client(self) -> TestClient:
        return TestClient(self.client.app)

    def admin_client(self) -> TestClient:
        c = self.new_client()
        assert self.login(*ADMIN, client=c).status_code == 200
        return c

    def user_id(self, login: str) -> int:
        row = self.store.get_user_by_login(login)
        assert row
        return int(row["id"])


@pytest.fixture(autouse=True)
def fast_hash(monkeypatch: pytest.MonkeyPatch) -> None:
    """600 000 итераций в каждом тесте — минуты; формат хэша проверяет test_auth."""
    monkeypatch.setattr(panel.auth, "PBKDF2_ITERATIONS", 1000)


@pytest.fixture
def env(tmp_path: Path) -> Iterator[Env]:
    db = tmp_path / "panel.db"
    store = Store(db)
    auth = AuthManager(store)
    auth.admin_login, auth.admin_pwd = ADMIN
    auth.operator_login, auth.operator_pwd = OPERATOR
    auth.pc_admin_login, auth.pc_admin_pwd = "pcadmin", "example-pcadmin-password"
    auth.bearer_token = BEARER
    clock = Clock()
    settings = Settings.model_validate(
        {"PANEL_ADMIN_LOGIN": ADMIN[0], "PANEL_DATA_DIR": str(tmp_path), "PANEL_DB_PATH": str(db)}
    )
    parking = ParkingAdapter(
        base_url="http://p:8081",
        token="example-token",
        client=httpx.Client(
            transport=httpx.MockTransport(lambda r: httpx.Response(200, json={})), base_url="http://p:8081"
        ),
    )
    from video_access import AuthenticatedClient

    video = VideoApiSource(
        VideoApiConfig(url="http://v:8082", token="example-token", timeout=5.0),
        http_client=AuthenticatedClient(base_url="http://v:8082", token="example-token"),
    )
    intercom = IntercomService(store, logs_dir=tmp_path / "logs")
    pc_admin = PcAdminAdapter(
        "http://pc-admin:8087",
        "example-pc-token",
        client=httpx.Client(
            transport=httpx.MockTransport(lambda r: httpx.Response(200, json={"ok": True})),
            base_url="http://pc-admin:8087",
        ),
    )
    accounts = AccountService(store, auth, clock=clock)
    app = create_app(settings, store, auth, parking, video, intercom, pc_admin, accounts)
    yield Env(TestClient(app), store, auth, clock, db)


def approve(env: Env, login: str, role: str | None) -> None:
    admin = env.admin_client()
    resp = admin.patch(f"/api/v1/admin/users/{env.user_id(login)}", json={"role": role})
    assert resp.status_code == 200, resp.text


# --- проверки полей ----------------------------------------------------------------------------
@pytest.mark.parametrize("name", ["Иван", "Иванов1 Иван", "Иванов <b> Иван", "-----", "Ив", "x" * 121, "", "   "])
def test_full_name_rejected(name: str) -> None:
    with pytest.raises(APIProblem) as exc:
        check_full_name(name)
    assert exc.value.status == 400
    assert name.strip() not in exc.value.detail or not name.strip()


@pytest.mark.parametrize("name", ["Иванов Иван", "Иванов-Петров Иван И.", "О'Коннор Шон", "Тестов  Тест   Тестович"])
def test_full_name_accepted(name: str) -> None:
    assert check_full_name(name) == " ".join(name.split())


def test_full_name_key_ignores_case_and_spaces() -> None:
    assert full_name_key("  ИВАНОВ   иван ") == full_name_key("Иванов Иван")


@pytest.mark.parametrize("login", ["ab", "a" * 33, "bad login", "логин", "a/b", "a@b", ""])
def test_login_rejected(login: str) -> None:
    with pytest.raises(APIProblem) as exc:
        check_login(login)
    assert exc.value.status == 400


def test_login_lowercased() -> None:
    assert check_login("Test.User_1-x") == "test.user_1-x"


@pytest.mark.parametrize("pwd", ["short", "x" * 129, " leading-space-pwd", "trailing-space-pwd "])
def test_password_rejected(pwd: str) -> None:
    with pytest.raises(APIProblem):
        check_password(pwd, "someone")


def test_password_equal_to_login_rejected() -> None:
    with pytest.raises(APIProblem):
        check_password("Same-Login-1", "same-login-1")


# --- регистрация -------------------------------------------------------------------------------
def test_register_creates_pending_user_without_login(env: Env) -> None:
    resp = env.register()
    assert resp.status_code == 201
    assert resp.json() == {"ok": True, "message": "Заявка отправлена, доступ даст администратор"}
    assert "set-cookie" not in resp.headers
    assert env.client.get("/api/v1/auth/me").json()["authenticated"] is False
    row = env.store.get_user_by_login("test.user")
    assert row and row["role"] is None and row["disabled"] == 0
    assert row["password_hash"].startswith("pbkdf2_sha256$") and PWD not in row["password_hash"]


def test_register_ignores_role_in_body(env: Env) -> None:
    assert env.register(role="admin", disabled=False, id=1).status_code == 201
    row = env.store.get_user_by_login("test.user")
    assert row and row["role"] is None


def test_register_validation_returns_400_with_hint(env: Env) -> None:
    resp = env.register(name="Иван")
    assert resp.status_code == 400
    assert resp.json()["code"] == "validation_failed"
    assert "ФИО" in resp.json()["detail"]
    assert env.register(login="x").status_code == 400
    assert env.register(password="abc").status_code == 400
    assert env.client.post("/api/v1/auth/register", json={}).status_code == 400
    assert env.store.list_users() == []


def test_register_duplicate_login_any_case(env: Env) -> None:
    assert env.register().status_code == 201
    resp = env.register(name="Другой Человек Иванович", login="TEST.user")
    assert resp.status_code == 409
    assert len(env.store.list_users()) == 1


def test_register_duplicate_full_name_ignores_case_and_spaces(env: Env) -> None:
    assert env.register().status_code == 201
    resp = env.register(name="  тестов   ТЕСТ тестович ", login="other.login")
    assert resp.status_code == 409
    assert "ФИО" in resp.json()["detail"]
    assert NAME.casefold() not in resp.text.casefold()


@pytest.mark.parametrize(
    "login", ["testadmin", "TestAdmin", "testoperator", "pcadmin", "gateway_service", "Gateway_Service"]
)
def test_register_reserved_logins(env: Env, login: str) -> None:
    resp = env.register(login=login)
    assert resp.status_code == 409
    assert env.store.list_users() == []


def test_register_rate_limit_per_ip(env: Env) -> None:
    for i in range(5):
        assert env.register(name=f"Тестов Пользователь{'а' * (i + 1)}", login=f"user{i}").status_code == 201
    resp = env.register(name="Шестой Пользователь Тест", login="user6")
    assert resp.status_code == 429
    assert int(resp.headers["retry-after"]) > 0
    env.clock.now += 3601
    assert env.register(name="Шестой Пользователь Тест", login="user6").status_code == 201


def test_register_pending_cap(env: Env) -> None:
    for i in range(50):
        env.store.create_user(f"Пользователь Номер{'б' * (i + 1)}", f"key{i}", f"cap{i}", "x")
    resp = env.register()
    assert resp.status_code == 409
    assert "заяв" in resp.json()["detail"].lower()
    # назначенная роль освобождает место
    env.store.update_user_access(1, "operator", False, drop_sessions=False)
    assert env.register().status_code == 201


def test_register_respects_allowed_ips(env: Env, monkeypatch: pytest.MonkeyPatch) -> None:
    env.client.app.state.settings.allowed_ips = "10.1.2.3"  # type: ignore[attr-defined]
    monkeypatch.setattr("panel.api.security.get_client_ip", lambda request: "203.0.113.9")
    monkeypatch.setattr("panel.api.accounts.get_client_ip", lambda request: "203.0.113.9")
    resp = env.register()
    assert resp.status_code == 403
    assert env.store.list_users() == []


def test_register_audit_has_login_but_no_full_name(env: Env) -> None:
    assert env.register().status_code == 201
    entries = [e for e in env.store.list_audit() if e["action"] == "user_register"]
    assert len(entries) == 1
    assert entries[0]["user_login"] == "test.user" and entries[0]["role"] == "none"
    assert entries[0]["resource_id"] == str(env.user_id("test.user"))


# --- вход --------------------------------------------------------------------------------------
def test_builtin_accounts_still_log_in(env: Env) -> None:
    assert env.login(*ADMIN).json()["role"] == "admin"
    assert env.login(*OPERATOR).json()["role"] == "operator"
    assert env.login("pcadmin", "example-pcadmin-password").json()["role"] == "pc_admin"


def test_login_pending_user_gets_403(env: Env) -> None:
    env.register()
    resp = env.login("test.user", PWD)
    assert resp.status_code == 403
    assert resp.json()["code"] == "account_pending"
    assert "ожидает назначения роли" in resp.json()["detail"]
    assert "set-cookie" not in resp.headers


def test_login_wrong_password_for_pending_user_is_401_not_403(env: Env) -> None:
    env.register()
    resp = env.login("test.user", "wrong-password-xx")
    assert resp.status_code == 401 and resp.json()["detail"] == "Неверный логин или пароль"


@pytest.mark.parametrize("role", ["operator", "pc_admin", "admin"])
def test_login_with_assigned_role(env: Env, role: str) -> None:
    env.register()
    approve(env, "test.user", role)
    c = env.new_client()
    resp = env.login("TEST.User", PWD, client=c)  # логин без учёта регистра
    assert resp.status_code == 200
    assert resp.json()["role"] == role and resp.json()["user"] == "test.user"
    assert resp.json()["can_manage_users"] is (role == "admin")
    me = c.get("/api/v1/auth/me").json()
    assert me["role"] == role and me["can_manage_users"] is (role == "admin")


def test_login_disabled_user_gets_403(env: Env) -> None:
    env.register()
    approve(env, "test.user", "operator")
    admin = env.admin_client()
    assert admin.patch(f"/api/v1/admin/users/{env.user_id('test.user')}", json={"disabled": True}).status_code == 200
    resp = env.login("test.user", PWD)
    assert resp.status_code == 403 and resp.json()["code"] == "account_disabled"


def test_login_unknown_user_same_answer_as_wrong_password(env: Env) -> None:
    env.register()
    unknown = env.login("nobody.here", "whatever-password")
    wrong = env.login("test.user", "whatever-password")
    assert unknown.status_code == wrong.status_code == 401
    assert unknown.json()["detail"] == wrong.json()["detail"]
    assert unknown.json()["code"] == wrong.json()["code"]


def test_unknown_login_still_runs_password_check(env: Env, monkeypatch: pytest.MonkeyPatch) -> None:
    """Неизвестный логин сверяется с хэшем-пустышкой: время ответа не выдаёт отсутствие логина."""
    calls: list[str] = []

    def spy(password: str, stored: str) -> bool:
        calls.append(stored)
        return verify_password(password, stored)

    monkeypatch.setattr("panel.accounts.verify_password", spy)
    env.login("nobody.here", "whatever-password")
    assert len(calls) == 1 and calls[0].startswith("pbkdf2_sha256$")


def test_table_user_cannot_take_builtin_login(env: Env) -> None:
    """Даже если в таблице окажется одноимённая запись, вход по логину встроенной учётки в таблицу не ходит."""
    env.store.create_user("Подставной Админ Тест", "k1", "testadmin", hash_password("planted-password-1"))
    env.store.update_user_access(1, "admin", False, drop_sessions=False)
    assert env.login("testadmin", "planted-password-1").status_code == 401
    assert env.login(*ADMIN).status_code == 200


def test_login_lockout_after_five_failures(env: Env) -> None:
    env.register()
    for _ in range(5):
        assert env.login("test.user", "wrong-password-xx").status_code == 401
    blocked = env.login("test.user", PWD)  # даже верный пароль
    assert blocked.status_code == 429
    assert int(blocked.headers["retry-after"]) > 0
    assert blocked.json()["code"] == "rate_limited"
    assert [e for e in env.store.list_audit() if e["action"] == "user_login_blocked"]
    env.clock.now += 15 * 60 + 2
    approve(env, "test.user", "operator")
    assert env.login("test.user", PWD).status_code == 200


def test_lockout_is_per_login_and_ip(env: Env) -> None:
    for _ in range(5):
        env.login("test.user", "wrong-password-xx")
    assert env.login("test.user", PWD).status_code == 429
    assert env.login(*ADMIN).status_code == 200  # другой логин с того же IP не затронут
    # тот же логин с другого IP
    env.client.app.state.accounts.throttle.key = lambda login, ip: (login.lower(), "198.51.100.7")  # type: ignore[attr-defined]
    assert env.login("test.user", "wrong-password-xx").status_code == 401


def test_success_resets_failure_counter(env: Env) -> None:
    env.register()
    approve(env, "test.user", "operator")
    for _ in range(4):
        env.login("test.user", "wrong-password-xx")
    assert env.login("test.user", PWD).status_code == 200
    for _ in range(4):
        assert env.login("test.user", "wrong-password-xx").status_code == 401


def test_lockout_applies_to_builtin_accounts_too(env: Env) -> None:
    for _ in range(5):
        env.login(ADMIN[0], "wrong-password-xx")
    assert env.login(*ADMIN).status_code == 429


# --- управление --------------------------------------------------------------------------------
def test_admin_users_access_only_for_admins(env: Env) -> None:
    env.register()
    approve(env, "test.user", "operator")
    operator_from_table = env.new_client()
    assert env.login("test.user", PWD, client=operator_from_table).status_code == 200
    operator = env.new_client()
    assert env.login(*OPERATOR, client=operator).status_code == 200
    pc_admin = env.new_client()
    assert env.login("pcadmin", "example-pcadmin-password", client=pc_admin).status_code == 200
    uid = env.user_id("test.user")

    for client, expected in [
        (operator_from_table, 403),  # operator из таблицы
        (operator, 403),
        (pc_admin, 403),
        (env.new_client(), 401),  # гость
    ]:
        assert client.get("/api/v1/admin/users").status_code == expected
        assert client.patch(f"/api/v1/admin/users/{uid}", json={"role": "operator"}).status_code == expected
        assert client.delete(f"/api/v1/admin/users/{uid}").status_code == expected
    bearer = env.new_client()
    headers = {"Authorization": f"Bearer {BEARER}"}
    assert bearer.get("/api/v1/admin/users", headers=headers).status_code == 403
    assert bearer.patch(f"/api/v1/admin/users/{uid}", json={"role": "operator"}, headers=headers).status_code == 403
    assert bearer.delete(f"/api/v1/admin/users/{uid}", headers=headers).status_code == 403
    row = env.store.get_user(uid)
    assert row and row["role"] == "operator"  # ничего не изменилось

    assert env.admin_client().get("/api/v1/admin/users").status_code == 200


def test_table_admin_manages_accounts_but_not_himself(env: Env) -> None:
    env.register()
    env.register(name="Второй Человек Тестович", login="second")
    approve(env, "test.user", "admin")
    table_admin = env.new_client()
    assert env.login("test.user", PWD, client=table_admin).json()["can_manage_users"] is True
    assert table_admin.get("/api/v1/auth/me").json()["can_manage_users"] is True

    own, other = env.user_id("test.user"), env.user_id("second")
    listing = table_admin.get("/api/v1/admin/users")
    assert listing.status_code == 200 and listing.json()["pending_count"] == 1
    patched = table_admin.patch(f"/api/v1/admin/users/{other}", json={"role": "admin"})
    assert patched.status_code == 200 and patched.json()["role"] == "admin"
    assert table_admin.patch(f"/api/v1/admin/users/{other}", json={"disabled": True}).status_code == 200

    # свою запись менять нельзя: роль, отключение, удаление
    for call in (
        table_admin.patch(f"/api/v1/admin/users/{own}", json={"role": "operator"}),
        table_admin.patch(f"/api/v1/admin/users/{own}", json={"disabled": True}),
        table_admin.delete(f"/api/v1/admin/users/{own}"),
    ):
        assert call.status_code == 409 and call.json()["code"] == "self_change"
    row = env.store.get_user(own)
    assert row and row["role"] == "admin" and not row["disabled"]
    assert table_admin.get("/api/v1/auth/me").json()["authenticated"] is True

    assert table_admin.delete(f"/api/v1/admin/users/{other}").status_code == 204
    # встроенный администратор остаётся и видит таблицу
    assert env.admin_client().get("/api/v1/admin/users").status_code == 200


def test_can_manage_users_flag_only_for_admins(env: Env) -> None:
    admin = env.admin_client()
    assert admin.get("/api/v1/auth/me").json()["can_manage_users"] is True
    assert env.login(*ADMIN, client=env.new_client()).json()["can_manage_users"] is True
    operator = env.new_client()
    env.login(*OPERATOR, client=operator)
    assert operator.get("/api/v1/auth/me").json()["can_manage_users"] is False
    assert env.new_client().get("/api/v1/auth/me").json()["can_manage_users"] is False
    bearer_me = env.new_client().get("/api/v1/auth/me", headers={"Authorization": f"Bearer {BEARER}"}).json()
    assert bearer_me["can_manage_users"] is False


def test_bearer_service_session_cannot_manage_users(env: Env) -> None:
    session = env.auth.create_session("gateway_service", "admin", "127.0.0.1")
    session.session_id = "bearer_service"
    assert env.client.app.state.accounts.can_manage_users(session) is False  # type: ignore[attr-defined]


def test_list_users_by_full_name_without_login_and_hash(env: Env) -> None:
    env.register(name="Яковлев Яков Яковлевич", login="yak")
    env.register(name="Абрамов Абрам Абрамович", login="abr")
    env.register(name="Борисов Борис Борисович", login="bor")
    approve(env, "bor", "operator")
    data = env.admin_client().get("/api/v1/admin/users").json()
    assert data["pending_count"] == 2
    assert [u["full_name"] for u in data["items"]] == [
        "Абрамов Абрам Абрамович",
        "Яковлев Яков Яковлевич",
        "Борисов Борис Борисович",  # назначенные — после ожидающих
    ]
    assert set(data["items"][0]) == {"id", "full_name", "role", "disabled", "created_at"}
    raw = str(data)
    for secret in ("abr", "yak", "pbkdf2", "password_hash", "login"):
        assert secret not in raw
    assert data["items"][2]["role"] == "operator"
    assert data["items"][0]["created_at"].endswith("Z")


def test_patch_role_drops_sessions_and_audits(env: Env) -> None:
    env.register()
    approve(env, "test.user", "operator")
    user_client = env.new_client()
    assert env.login("test.user", PWD, client=user_client).status_code == 200
    assert user_client.get("/api/v1/system/log").status_code == 200
    assert env.store.count_sessions_of("test.user") == 1

    admin = env.admin_client()
    uid = env.user_id("test.user")
    resp = admin.patch(f"/api/v1/admin/users/{uid}", json={"role": "pc_admin"})
    assert resp.status_code == 200 and resp.json()["role"] == "pc_admin"
    assert env.store.count_sessions_of("test.user") == 0
    assert user_client.get("/api/v1/auth/me").json()["authenticated"] is False

    entries = {e["details"]: e for e in env.store.list_audit() if e["action"] == "user_role_change"}
    assert set(entries) == {"роль: нет → operator", "роль: operator → pc_admin"}
    entry = entries["роль: operator → pc_admin"]
    assert entry["resource_id"] == str(uid) and entry["user_login"] == ADMIN[0]


def test_patch_same_role_keeps_sessions(env: Env) -> None:
    env.register()
    approve(env, "test.user", "operator")
    user_client = env.new_client()
    env.login("test.user", PWD, client=user_client)
    env.admin_client().patch(f"/api/v1/admin/users/{env.user_id('test.user')}", json={"role": "operator"})
    assert env.store.count_sessions_of("test.user") == 1


def test_patch_null_role_revokes_access(env: Env) -> None:
    env.register()
    approve(env, "test.user", "operator")
    resp = env.admin_client().patch(f"/api/v1/admin/users/{env.user_id('test.user')}", json={"role": None})
    assert resp.status_code == 200 and resp.json()["role"] is None
    assert env.login("test.user", PWD).status_code == 403


def test_disable_and_enable_drop_sessions_and_audit(env: Env) -> None:
    env.register()
    approve(env, "test.user", "operator")
    user_client = env.new_client()
    env.login("test.user", PWD, client=user_client)
    admin = env.admin_client()
    uid = env.user_id("test.user")
    assert admin.patch(f"/api/v1/admin/users/{uid}", json={"disabled": True}).json()["disabled"] is True
    assert env.store.count_sessions_of("test.user") == 0
    assert user_client.get("/api/v1/auth/me").json()["authenticated"] is False
    assert admin.patch(f"/api/v1/admin/users/{uid}", json={"disabled": False}).json()["disabled"] is False
    actions = {e["action"] for e in env.store.list_audit()}
    assert {"user_disable", "user_enable"} <= actions
    assert env.login("test.user", PWD).status_code == 200


@pytest.mark.parametrize(
    "body",
    [{}, {"role": "root"}, {"role": 5}, {"disabled": "yes"}, {"role": ["admin"]}],
)
def test_patch_validation(env: Env, body: dict[str, Any]) -> None:
    env.register()
    uid = env.user_id("test.user")
    assert env.admin_client().patch(f"/api/v1/admin/users/{uid}", json=body).status_code == 400
    row = env.store.get_user(uid)
    assert row and row["role"] is None


def test_patch_and_delete_unknown_user(env: Env) -> None:
    admin = env.admin_client()
    assert admin.patch("/api/v1/admin/users/999", json={"disabled": True}).status_code == 404
    assert admin.delete("/api/v1/admin/users/999").status_code == 404
    assert admin.patch("/api/v1/admin/users/0", json={"disabled": True}).status_code == 400


def test_delete_user_removes_sessions(env: Env) -> None:
    env.register()
    approve(env, "test.user", "operator")
    user_client = env.new_client()
    env.login("test.user", PWD, client=user_client)
    uid = env.user_id("test.user")
    resp = env.admin_client().delete(f"/api/v1/admin/users/{uid}")
    assert resp.status_code == 204 and resp.content == b""
    assert env.store.get_user(uid) is None
    assert env.store.count_sessions_of("test.user") == 0
    assert user_client.get("/api/v1/auth/me").json()["authenticated"] is False
    assert env.login("test.user", PWD).status_code == 401
    entry = next(e for e in env.store.list_audit() if e["action"] == "user_delete")
    assert entry["resource_id"] == str(uid)
    assert env.register().status_code == 201  # логин и ФИО снова свободны


def test_roles_of_table_users_follow_rbac(env: Env) -> None:
    env.register()
    approve(env, "test.user", "pc_admin")
    c = env.new_client()
    env.login("test.user", PWD, client=c)
    assert c.get("/api/v1/pcadmin/info").status_code == 200
    assert c.post("/api/v1/video/sync/trigger").status_code == 403
    assert c.get("/api/v1/system/audit").status_code == 403


# --- миграция ----------------------------------------------------------------------------------
def test_migration_adds_users_without_touching_existing_tables(tmp_path: Path) -> None:
    import sqlite3

    from panel.store.store import connect, migrate

    db = connect(tmp_path / "old.db")
    first = list(migrate(db))
    assert first == ["0001", "0002", "0003", "0004", "0005", "0006", "0007"]
    names = {r[0] for r in db.execute("SELECT name FROM sqlite_master WHERE type='table'")}
    assert {"users", "sessions", "audit_log", "app_log", "settings", "service_codes", "mifare_cards"} <= names
    with pytest.raises(sqlite3.IntegrityError):
        db.execute(
            "INSERT INTO users(full_name, full_name_key, login, password_hash, role, disabled, created_at) "
            "VALUES('a','a','a','x','root',0,1)"
        )
    assert migrate(db) == []


# --- утечки ПДн и паролей ----------------------------------------------------------------------
def test_full_name_and_passwords_never_leak(
    env: Env, capfd: pytest.CaptureFixture[str], caplog: pytest.LogCaptureFixture
) -> None:
    caplog.set_level(logging.DEBUG)
    leak_name = "Секретнов Секрет Секретович"
    leak_pwd = "example-leak-password-123"
    outputs: list[str] = []

    def collect(resp: Any) -> None:
        outputs.append(resp.text)
        outputs.extend(f"{k}={v}" for k, v in resp.headers.items())

    collect(env.register(name=leak_name, login="leak.test", password=leak_pwd))
    collect(env.register(name=leak_name, login="leak.other", password=leak_pwd))  # дубль ФИО → 409
    collect(env.register(name=leak_name + "1", login="leak.test", password=leak_pwd))  # ФИО с цифрой → 400
    collect(env.register(name="Другой Человек Тест", login="leak.test", password=leak_pwd))  # дубль логина → 409
    collect(env.register(name="Другой Человек Тест", login="leak.third", password="abc"))  # короткий пароль
    collect(env.login("leak.test", leak_pwd))  # 403 ожидает
    collect(env.login("leak.test", leak_pwd + "x"))  # 401
    admin = env.admin_client()
    uid = env.user_id("leak.test")
    admin.patch(f"/api/v1/admin/users/{uid}", json={"role": "operator"})
    admin.patch(f"/api/v1/admin/users/{uid}", json={"disabled": True})
    env.login("leak.test", leak_pwd)
    admin.delete(f"/api/v1/admin/users/{uid}")
    env.client.post("/api/v1/auth/register", content=b"{broken", headers={"content-type": "application/json"})

    # Ответы, кроме списка для встроенного администратора, ФИО и пароль не содержат.
    blob = "\n".join(outputs)
    assert leak_name not in blob and leak_pwd not in blob
    # Аудит, журнал приложения, лог процесса.
    audit = str(env.store.list_audit(limit=1000))
    app_log = str(env.store.list_log(limit=1000))
    out, err = capfd.readouterr()
    for text in (audit, app_log, out, err, caplog.text):
        assert leak_name not in text and "Секретнов" not in text
        assert leak_pwd not in text
    # В базе пароль только в виде хэша.
    dump = "\n".join(
        env.db.parent.joinpath(f).read_bytes().decode("latin-1")
        for f in ("panel.db", "panel.db-wal")
        if env.db.parent.joinpath(f).exists()
    )
    assert leak_pwd not in dump


def test_full_name_appears_only_in_admin_list(env: Env) -> None:
    env.register()
    assert NAME in env.admin_client().get("/api/v1/admin/users").text
    operator = env.new_client()
    env.login(*OPERATOR, client=operator)
    assert operator.get("/api/v1/admin/users").status_code == 403
    for path in ("/api/v1/system/audit", "/api/v1/system/log"):
        text = env.admin_client().get(path).text
        assert NAME not in text
