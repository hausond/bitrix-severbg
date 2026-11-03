from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="BackupFile")


@_attrs_define
class BackupFile:
    """
    Attributes:
        file (str):
        path (str):
        created (str | Unset):
        cameras (int | Unset):
        cameras_ok (int | Unset):
        plates_total (int | Unset):
        size (int | Unset):
        error (str | Unset): Файл не читается.
    """

    file: str
    path: str
    created: str | Unset = UNSET
    cameras: int | Unset = UNSET
    cameras_ok: int | Unset = UNSET
    plates_total: int | Unset = UNSET
    size: int | Unset = UNSET
    error: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        file = self.file

        path = self.path

        created = self.created

        cameras = self.cameras

        cameras_ok = self.cameras_ok

        plates_total = self.plates_total

        size = self.size

        error = self.error

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "file": file,
                "path": path,
            }
        )
        if created is not UNSET:
            field_dict["created"] = created
        if cameras is not UNSET:
            field_dict["cameras"] = cameras
        if cameras_ok is not UNSET:
            field_dict["cameras_ok"] = cameras_ok
        if plates_total is not UNSET:
            field_dict["plates_total"] = plates_total
        if size is not UNSET:
            field_dict["size"] = size
        if error is not UNSET:
            field_dict["error"] = error

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        file = d.pop("file")

        path = d.pop("path")

        created = d.pop("created", UNSET)

        cameras = d.pop("cameras", UNSET)

        cameras_ok = d.pop("cameras_ok", UNSET)

        plates_total = d.pop("plates_total", UNSET)

        size = d.pop("size", UNSET)

        error = d.pop("error", UNSET)

        backup_file = cls(
            file=file,
            path=path,
            created=created,
            cameras=cameras,
            cameras_ok=cameras_ok,
            plates_total=plates_total,
            size=size,
            error=error,
        )

        backup_file.additional_properties = d
        return backup_file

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
