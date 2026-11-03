from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="BackupSettings")


@_attrs_define
class BackupSettings:
    """
    Attributes:
        enabled (bool):
        time (str): Время ежедневного бэкапа, `ЧЧ:ММ` (местное).
        dir_ (str): Каталог бэкапов на диске сервиса.
        last (str): Время последнего бэкапа (ISO 8601, местное); не было — пустая строка.
        keep (int): Сколько последних бэкапов хранить (0 — без ограничения).
        templates_dir (str): Каталог CSV для прямой загрузки в камеру.
    """

    enabled: bool
    time: str
    dir_: str
    last: str
    keep: int
    templates_dir: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        enabled = self.enabled

        time = self.time

        dir_ = self.dir_

        last = self.last

        keep = self.keep

        templates_dir = self.templates_dir

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "enabled": enabled,
                "time": time,
                "dir": dir_,
                "last": last,
                "keep": keep,
                "templates_dir": templates_dir,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        enabled = d.pop("enabled")

        time = d.pop("time")

        dir_ = d.pop("dir")

        last = d.pop("last")

        keep = d.pop("keep")

        templates_dir = d.pop("templates_dir")

        backup_settings = cls(
            enabled=enabled,
            time=time,
            dir_=dir_,
            last=last,
            keep=keep,
            templates_dir=templates_dir,
        )

        backup_settings.additional_properties = d
        return backup_settings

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
