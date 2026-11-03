from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="BackupSettingsUpdate")


@_attrs_define
class BackupSettingsUpdate:
    """
    Attributes:
        dir_ (str | Unset):
        time (str | Unset):
        enabled (bool | Unset):
        keep (int | Unset):
        templates_dir (str | Unset):
    """

    dir_: str | Unset = UNSET
    time: str | Unset = UNSET
    enabled: bool | Unset = UNSET
    keep: int | Unset = UNSET
    templates_dir: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        dir_ = self.dir_

        time = self.time

        enabled = self.enabled

        keep = self.keep

        templates_dir = self.templates_dir

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if dir_ is not UNSET:
            field_dict["dir"] = dir_
        if time is not UNSET:
            field_dict["time"] = time
        if enabled is not UNSET:
            field_dict["enabled"] = enabled
        if keep is not UNSET:
            field_dict["keep"] = keep
        if templates_dir is not UNSET:
            field_dict["templates_dir"] = templates_dir

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        dir_ = d.pop("dir", UNSET)

        time = d.pop("time", UNSET)

        enabled = d.pop("enabled", UNSET)

        keep = d.pop("keep", UNSET)

        templates_dir = d.pop("templates_dir", UNSET)

        backup_settings_update = cls(
            dir_=dir_,
            time=time,
            enabled=enabled,
            keep=keep,
            templates_dir=templates_dir,
        )

        backup_settings_update.additional_properties = d
        return backup_settings_update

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
