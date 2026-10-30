from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="PlateList")


@_attrs_define
class PlateList:
    """
    Attributes:
        camera_id (str):  Example: cam-mkr17-1.
        group (int):  Example: 1.
        items (list[str]):  Example: ['A000AA00', 'B000BB00'].
        total (int):  Example: 2.
    """

    camera_id: str
    group: int
    items: list[str]
    total: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        camera_id = self.camera_id

        group = self.group

        items = self.items

        total = self.total

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "camera_id": camera_id,
                "group": group,
                "items": items,
                "total": total,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        camera_id = d.pop("camera_id")

        group = d.pop("group")

        items = cast(list[str], d.pop("items"))

        total = d.pop("total")

        plate_list = cls(
            camera_id=camera_id,
            group=group,
            items=items,
            total=total,
        )

        plate_list.additional_properties = d
        return plate_list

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
