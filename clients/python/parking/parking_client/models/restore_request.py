from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="RestoreRequest")


@_attrs_define
class RestoreRequest:
    """
    Attributes:
        camera_id (str | Unset): Только эта камера; не задана — все камеры бэкапа.
        remove_extra (bool | Unset):  Default: False.
        dry_run (bool | Unset):  Default: True.
    """

    camera_id: str | Unset = UNSET
    remove_extra: bool | Unset = False
    dry_run: bool | Unset = True
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        camera_id = self.camera_id

        remove_extra = self.remove_extra

        dry_run = self.dry_run

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if camera_id is not UNSET:
            field_dict["camera_id"] = camera_id
        if remove_extra is not UNSET:
            field_dict["remove_extra"] = remove_extra
        if dry_run is not UNSET:
            field_dict["dry_run"] = dry_run

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        camera_id = d.pop("camera_id", UNSET)

        remove_extra = d.pop("remove_extra", UNSET)

        dry_run = d.pop("dry_run", UNSET)

        restore_request = cls(
            camera_id=camera_id,
            remove_extra=remove_extra,
            dry_run=dry_run,
        )

        restore_request.additional_properties = d
        return restore_request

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
