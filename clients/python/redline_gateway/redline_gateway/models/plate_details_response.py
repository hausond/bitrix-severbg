from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.plate_info import PlateInfo


T = TypeVar("T", bound="PlateDetailsResponse")


@_attrs_define
class PlateDetailsResponse:
    """
    Attributes:
        camera_id (str):  Example: cam-mkr17-1.
        group (int):  Example: 1.
        items (list[PlateInfo]):
        total (int):  Example: 2.
    """

    camera_id: str
    group: int
    items: list[PlateInfo]
    total: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        camera_id = self.camera_id

        group = self.group

        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)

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
        from ..models.plate_info import PlateInfo  # noqa: PLC0415

        d = dict(src_dict)
        camera_id = d.pop("camera_id")

        group = d.pop("group")

        items = []
        _items = d.pop("items")
        for items_item_data in _items:
            items_item = PlateInfo.from_dict(items_item_data)

            items.append(items_item)

        total = d.pop("total")

        plate_details_response = cls(
            camera_id=camera_id,
            group=group,
            items=items,
            total=total,
        )

        plate_details_response.additional_properties = d
        return plate_details_response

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
