from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="CameraItem")


@_attrs_define
class CameraItem:
    """
    Attributes:
        id (str):  Example: cam-mkr17-1.
        name (str):  Example: Строение 1 (мкр. 17).
        park (str):  Example: 51.
        addr (str):  Example: г. Нефтеюганск, мкр. 17, строение 1.
        group (int):  Example: 1.
        is_online (bool): Доступность камеры по TCP/HTTP.
        has_session (bool): Наличие сохранённого токена сессии в памяти.
        in_cooldown (bool): Находится ли камера в защитном кулдауне против бана IP.
        cooldown_remaining_seconds (float): Оставшееся время защитного кулдауна в секундах.
        failed_login_attempts (int): Число подряд неудачных попыток аутентификации.
        last_authenticated_at (datetime.datetime | None): Время последней успешной аутентификации (RFC 3339 UTC).
    """

    id: str
    name: str
    park: str
    addr: str
    group: int
    is_online: bool
    has_session: bool
    in_cooldown: bool
    cooldown_remaining_seconds: float
    failed_login_attempts: int
    last_authenticated_at: datetime.datetime | None
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        name = self.name

        park = self.park

        addr = self.addr

        group = self.group

        is_online = self.is_online

        has_session = self.has_session

        in_cooldown = self.in_cooldown

        cooldown_remaining_seconds = self.cooldown_remaining_seconds

        failed_login_attempts = self.failed_login_attempts

        last_authenticated_at: None | str
        if isinstance(self.last_authenticated_at, datetime.datetime):
            last_authenticated_at = self.last_authenticated_at.isoformat()
        else:
            last_authenticated_at = self.last_authenticated_at

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "name": name,
                "park": park,
                "addr": addr,
                "group": group,
                "is_online": is_online,
                "has_session": has_session,
                "in_cooldown": in_cooldown,
                "cooldown_remaining_seconds": cooldown_remaining_seconds,
                "failed_login_attempts": failed_login_attempts,
                "last_authenticated_at": last_authenticated_at,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        park = d.pop("park")

        addr = d.pop("addr")

        group = d.pop("group")

        is_online = d.pop("is_online")

        has_session = d.pop("has_session")

        in_cooldown = d.pop("in_cooldown")

        cooldown_remaining_seconds = d.pop("cooldown_remaining_seconds")

        failed_login_attempts = d.pop("failed_login_attempts")

        def _parse_last_authenticated_at(data: object) -> datetime.datetime | None:
            if data is None:
                return data
            try:
                if not isinstance(data, str):
                    raise TypeError()
                last_authenticated_at_type_0 = datetime.datetime.fromisoformat(data)

                return last_authenticated_at_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(datetime.datetime | None, data)

        last_authenticated_at = _parse_last_authenticated_at(d.pop("last_authenticated_at"))

        camera_item = cls(
            id=id,
            name=name,
            park=park,
            addr=addr,
            group=group,
            is_online=is_online,
            has_session=has_session,
            in_cooldown=in_cooldown,
            cooldown_remaining_seconds=cooldown_remaining_seconds,
            failed_login_attempts=failed_login_attempts,
            last_authenticated_at=last_authenticated_at,
        )

        camera_item.additional_properties = d
        return camera_item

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
