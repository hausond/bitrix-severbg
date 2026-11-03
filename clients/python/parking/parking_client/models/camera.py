from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.camera_session import CameraSession


T = TypeVar("T", bound="Camera")


@_attrs_define
class Camera:
    """
    Attributes:
        id (str):  Example: cam-mkr17-1.
        name (str):
        park (str): Значение поля «адрес паркинга» заявки.
        host (str):
        group (int):
        last_ts (int | None): Время последней проверки (unix, с); проверок не было — `null`.
        ping_ok (bool):
        ping_ms (float | None):
        http_ok (bool):
        site_version (str):
        plates_count (int | None): Номеров при последней проверке; номера не читались — `null`.
        plates_ts (int | None): Время снимка номеров (unix, с); снимка нет — `null`.
        uptime_24h (float): Доля успешных проверок за 24 ч, %.
        error (str):
        session (CameraSession | Unset): Сессия камеры без учётных данных.
    """

    id: str
    name: str
    park: str
    host: str
    group: int
    last_ts: int | None
    ping_ok: bool
    ping_ms: float | None
    http_ok: bool
    site_version: str
    plates_count: int | None
    plates_ts: int | None
    uptime_24h: float
    error: str
    session: CameraSession | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        name = self.name

        park = self.park

        host = self.host

        group = self.group

        last_ts: int | None
        last_ts = self.last_ts

        ping_ok = self.ping_ok

        ping_ms: float | None
        ping_ms = self.ping_ms

        http_ok = self.http_ok

        site_version = self.site_version

        plates_count: int | None
        plates_count = self.plates_count

        plates_ts: int | None
        plates_ts = self.plates_ts

        uptime_24h = self.uptime_24h

        error = self.error

        session: dict[str, Any] | Unset = UNSET
        if not isinstance(self.session, Unset):
            session = self.session.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "name": name,
                "park": park,
                "host": host,
                "group": group,
                "last_ts": last_ts,
                "ping_ok": ping_ok,
                "ping_ms": ping_ms,
                "http_ok": http_ok,
                "site_version": site_version,
                "plates_count": plates_count,
                "plates_ts": plates_ts,
                "uptime_24h": uptime_24h,
                "error": error,
            }
        )
        if session is not UNSET:
            field_dict["session"] = session

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.camera_session import CameraSession  # noqa: PLC0415

        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        park = d.pop("park")

        host = d.pop("host")

        group = d.pop("group")

        def _parse_last_ts(data: object) -> int | None:
            if data is None:
                return data
            return cast(int | None, data)

        last_ts = _parse_last_ts(d.pop("last_ts"))

        ping_ok = d.pop("ping_ok")

        def _parse_ping_ms(data: object) -> float | None:
            if data is None:
                return data
            return cast(float | None, data)

        ping_ms = _parse_ping_ms(d.pop("ping_ms"))

        http_ok = d.pop("http_ok")

        site_version = d.pop("site_version")

        def _parse_plates_count(data: object) -> int | None:
            if data is None:
                return data
            return cast(int | None, data)

        plates_count = _parse_plates_count(d.pop("plates_count"))

        def _parse_plates_ts(data: object) -> int | None:
            if data is None:
                return data
            return cast(int | None, data)

        plates_ts = _parse_plates_ts(d.pop("plates_ts"))

        uptime_24h = d.pop("uptime_24h")

        error = d.pop("error")

        _session = d.pop("session", UNSET)
        session: CameraSession | Unset
        if isinstance(_session, Unset):
            session = UNSET
        else:
            session = CameraSession.from_dict(_session)

        camera = cls(
            id=id,
            name=name,
            park=park,
            host=host,
            group=group,
            last_ts=last_ts,
            ping_ok=ping_ok,
            ping_ms=ping_ms,
            http_ok=http_ok,
            site_version=site_version,
            plates_count=plates_count,
            plates_ts=plates_ts,
            uptime_24h=uptime_24h,
            error=error,
            session=session,
        )

        camera.additional_properties = d
        return camera

    @property
    def additional_keys(self) -> list[str]:
        return list(self.additional_properties.keys())

    def __getitem__(self, key: str) -> Any:
        return self.additional_properties[key]

    def __setitem__(self, key: str, value: Any) -> None:
        self.additional_properties[key] = value

    def __delitem__(self, key: str) -> None:
        del self.additional_properties[key]

    def __contains__(self, key: str) -> bool:
        return key in self.additional_properties
