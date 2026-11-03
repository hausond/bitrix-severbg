"""Схемы запросов и ответов REST API (Pydantic v2)."""

from __future__ import annotations

from typing import Literal

from pydantic import BaseModel, Field


class Health(BaseModel):
    status: Literal["pass", "fail"] = "pass"


class ReadinessCheck(BaseModel):
    name: str
    status: Literal["pass", "fail"] = "pass"
    message: str = ""


class Readiness(BaseModel):
    status: Literal["pass", "fail"] = "pass"
    checks: list[ReadinessCheck] = Field(default_factory=list)


class CameraItem(BaseModel):
    id: str
    name: str
    park: str
    addr: str
    group: int = 1
    is_online: bool
    has_session: bool
    in_cooldown: bool
    cooldown_remaining_seconds: float
    failed_login_attempts: int
    last_authenticated_at: str | None = None
    tcp_ok: bool = False
    tcp_ms: float | None = None
    http_ok: bool = False
    site_version: str = ""
    error: str = ""


class CameraList(BaseModel):
    items: list[CameraItem]
    total: int


class PlateList(BaseModel):
    camera_id: str
    group: int = 1
    items: list[str]
    total: int


class PlateInfo(BaseModel):
    plate: str
    group: int = 1
    plate_color: int = 5
    color_name: str | None = "Прочее"
    owner: str = ""
    phone: str = ""
    car_brand: str = ""
    car_type: str = ""
    remark: str = ""


class PlateDetailsRequest(BaseModel):
    group: int = 1
    plate_ids: list[str]


class PlateDetailsResponse(BaseModel):
    camera_id: str
    group: int = 1
    items: list[PlateInfo]
    total: int


class PlateCreateRequest(BaseModel):
    plate: str
    group: int = 1
    plate_color: int = 5
    owner: str = ""
    phone: str = ""
    place: str = ""
    car_brand: str = ""
    car_type: str = ""
    remark: str = ""


class PlateChangeRequest(BaseModel):
    new_plate: str
    group: int = 1
    plate_color: int = 5
    owner: str = ""
    phone: str = ""
    place: str = ""
    car_brand: str = ""
    car_type: str = ""
    remark: str = ""


class PlateOperationResult(BaseModel):
    camera_id: str
    operation: Literal["add", "remove", "change"]
    plate: str
    new_plate: str | None = None
    group: int = 1
    result: str = "ok"
    message: str = ""


class ProblemDetails(BaseModel):
    type: str = "about:blank"
    title: str
    status: int
    code: str
    detail: str | None = None
    request_id: str | None = None
