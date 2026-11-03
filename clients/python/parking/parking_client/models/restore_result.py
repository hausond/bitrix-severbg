from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.restore_camera import RestoreCamera


T = TypeVar("T", bound="RestoreResult")


@_attrs_define
class RestoreResult:
    """
    Attributes:
        dry_run (bool):
        cameras (list[RestoreCamera]):
        added (int):
        removed (int):
        skipped (int):
        errors (int):
    """

    dry_run: bool
    cameras: list[RestoreCamera]
    added: int
    removed: int
    skipped: int
    errors: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        dry_run = self.dry_run

        cameras = []
        for cameras_item_data in self.cameras:
            cameras_item = cameras_item_data.to_dict()
            cameras.append(cameras_item)

        added = self.added

        removed = self.removed

        skipped = self.skipped

        errors = self.errors

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "dry_run": dry_run,
                "cameras": cameras,
                "added": added,
                "removed": removed,
                "skipped": skipped,
                "errors": errors,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.restore_camera import RestoreCamera  # noqa: PLC0415

        d = dict(src_dict)
        dry_run = d.pop("dry_run")

        cameras = []
        _cameras = d.pop("cameras")
        for cameras_item_data in _cameras:
            cameras_item = RestoreCamera.from_dict(cameras_item_data)

            cameras.append(cameras_item)

        added = d.pop("added")

        removed = d.pop("removed")

        skipped = d.pop("skipped")

        errors = d.pop("errors")

        restore_result = cls(
            dry_run=dry_run,
            cameras=cameras,
            added=added,
            removed=removed,
            skipped=skipped,
            errors=errors,
        )

        restore_result.additional_properties = d
        return restore_result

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
