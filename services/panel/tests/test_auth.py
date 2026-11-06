"""
test_auth.py — тесты авторизации и аутентификации панели.
"""

from __future__ import annotations

import hashlib
from pathlib import Path

import pytest

from panel.auth import AuthManager, hash_password, verify_password
from panel.store.store import Store


@pytest.fixture
def store(tmp_path: Path) -> Store:
    db_file = tmp_path / "test_auth.db"
    return Store(db_file)


def test_hash_and_verify_password() -> None:
    raw = "secret123"
    hashed = hash_password(raw)
    assert hashed.startswith("pbkdf2_sha256$600000$")
    assert verify_password(raw, hashed)
    assert not verify_password("wrong_password", hashed)
    assert not verify_password("", hashed)


def test_old_hash_with_100000_iterations_still_verifies() -> None:
    salt = bytes.fromhex("00112233445566778899aabbccddeeff")
    dk = hashlib.pbkdf2_hmac("sha256", b"old-password", salt, 100_000)
    old = f"pbkdf2_sha256$100000${salt.hex()}${dk.hex()}"
    assert verify_password("old-password", old)
    assert not verify_password("other-password", old)


def test_plain_password_fallback() -> None:
    assert verify_password("simple_pwd", "simple_pwd")
    assert not verify_password("simple_pwd", "wrong_pwd")


def test_auth_manager_credentials(store: Store, monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("PANEL_ADMIN_LOGIN", "myadmin")
    monkeypatch.setenv("PANEL_ADMIN_PASSWORD", "adminpass")
    monkeypatch.setenv("PANEL_OPERATOR_LOGIN", "myop")
    monkeypatch.setenv("PANEL_OPERATOR_PASSWORD", "oppass")

    mgr = AuthManager(store)

    assert mgr.authenticate_credentials("myadmin", "adminpass") == ("myadmin", "admin")
    assert mgr.authenticate_credentials("myop", "oppass") == ("myop", "operator")
    assert mgr.authenticate_credentials("myadmin", "wrong") is None
    assert mgr.authenticate_credentials("unknown", "adminpass") is None


def test_auth_manager_sessions(store: Store) -> None:
    mgr = AuthManager(store)
    sess = mgr.create_session("admin", "admin", ip_address="127.0.0.1", ttl_seconds=3600)
    assert sess.user_login == "admin"
    assert sess.role == "admin"

    # Validate header retrieval with cookie
    headers = {"Cookie": f"panel_session={sess.session_id}"}
    retrieved = mgr.get_session_from_headers(headers, "127.0.0.1")
    assert retrieved is not None
    assert retrieved.session_id == sess.session_id
    assert retrieved.user_login == "admin"


def test_auth_manager_bearer(store: Store, monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("PANEL_BEARER_TOKEN", "example-bearer-token")
    mgr = AuthManager(store)

    valid_hdr = {"Authorization": "Bearer example-bearer-token"}
    sess = mgr.get_session_from_headers(valid_hdr)
    assert sess is not None
    assert sess.role == "admin"

    invalid_hdr = {"Authorization": "Bearer wrong-token"}
    assert mgr.get_session_from_headers(invalid_hdr) is None


@pytest.mark.parametrize(
    ("user_role", "required_role", "allowed"),
    [
        ("admin", "admin", True),
        ("admin", "operator", True),
        ("admin", "pc_admin", True),
        ("operator", "operator", True),
        ("operator", "admin", False),
        ("operator", "pc_admin", False),
        ("pc_admin", "pc_admin", True),
        ("pc_admin", "operator", False),
        ("pc_admin", "admin", False),
        ("guest", "operator", False),
    ],
)
def test_has_permission_roles(user_role: str, required_role: str, allowed: bool) -> None:
    assert AuthManager.has_permission(user_role, required_role) is allowed
