from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="RestoreCamera")


@_attrs_define
class RestoreCamera:
    """
    Attributes:
        camera_id (None | str):
        added (int | Unset):
        removed (int | Unset):
        skipped (bool | int | Unset): Число пропущенных номеров или `true`, если камера пропущена целиком.
        reason (str | Unset):
        error (str | Unset):
    """

    camera_id: None | str
    added: int | Unset = UNSET
    removed: int | Unset = UNSET
    skipped: bool | int | Unset = UNSET
    reason: str | Unset = UNSET
    error: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        camera_id: None | str
        camera_id = self.camera_id

        added = self.added

        removed = self.removed

        skipped: bool | int | Unset
        if isinstance(self.skipped, Unset):
            skipped = UNSET
        else:
            skipped = self.skipped

        reason = self.reason

        error = self.error

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "camera_id": camera_id,
            }
        )
        if added is not UNSET:
            field_dict["added"] = added
        if removed is not UNSET:
            field_dict["removed"] = removed
        if skipped is not UNSET:
            field_dict["skipped"] = skipped
        if reason is not UNSET:
            field_dict["reason"] = reason
        if error is not UNSET:
            field_dict["error"] = error

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)

        def _parse_camera_id(data: object) -> None | str:
            if data is None:
                return data
            return cast(None | str, data)

        camera_id = _parse_camera_id(d.pop("camera_id"))

        added = d.pop("added", UNSET)

        removed = d.pop("removed", UNSET)

        def _parse_skipped(data: object) -> bool | int | Unset:
            if isinstance(data, Unset):
                return data
            return cast(bool | int | Unset, data)

        skipped = _parse_skipped(d.pop("skipped", UNSET))

        reason = d.pop("reason", UNSET)

        error = d.pop("error", UNSET)

        restore_camera = cls(
            camera_id=camera_id,
            added=added,
            removed=removed,
            skipped=skipped,
            reason=reason,
            error=error,
        )

        restore_camera.additional_properties = d
        return restore_camera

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
