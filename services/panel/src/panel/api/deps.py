"""Общие зависимости и пути маршрутов панели."""

from pathlib import Path

from fastapi import Request

from panel.adapters.parking import ParkingAdapter
from panel.adapters.video_source import VideoApiSource
from panel.auth import AuthManager
from panel.intercom_service import IntercomService
from panel.store import Store

HERE = Path(__file__).resolve().parent.parent


def _find_repo_root() -> Path | None:
    cur = Path(__file__).resolve()
    for parent in cur.parents:
        if (parent / "api").is_dir() and (parent / "services").is_dir():
            return parent
    return None


REPO_ROOT = _find_repo_root()
OPENAPI_SPEC = (REPO_ROOT / "api" / "panel.v1.yaml") if REPO_ROOT else None
UI_HTML_PATH = HERE / "ui.html"
# История изменений панели: services/panel/CHANGELOG.md (в образе — /app/CHANGELOG.md).
CHANGELOG_PATH = HERE.parents[1] / "CHANGELOG.md"


def store_dep(request: Request) -> Store:
    return request.app.state.store  # type: ignore[no-any-return]


def parking_dep(request: Request) -> ParkingAdapter:
    return request.app.state.parking  # type: ignore[no-any-return]


def video_dep(request: Request) -> VideoApiSource:
    return request.app.state.video  # type: ignore[no-any-return]


def intercom_dep(request: Request) -> IntercomService:
    return request.app.state.intercom  # type: ignore[no-any-return]


def auth_dep(request: Request) -> AuthManager:
    return request.app.state.auth  # type: ignore[no-any-return]
