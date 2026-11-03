from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.plate_detail import PlateDetail


T = TypeVar("T", bound="PlateDetailsSnapshot")


@_attrs_define
class PlateDetailsSnapshot:
    """
    Attributes:
        ts (int):
        details (list[PlateDetail]):
    """

    ts: int
    details: list[PlateDetail]
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        ts = self.ts

        details = []
        for details_item_data in self.details:
            details_item = details_item_data.to_dict()
            details.append(details_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "ts": ts,
                "details": details,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.plate_detail import PlateDetail  # noqa: PLC0415

        d = dict(src_dict)
        ts = d.pop("ts")

        details = []
        _details = d.pop("details")
        for details_item_data in _details:
            details_item = PlateDetail.from_dict(details_item_data)

            details.append(details_item)

        plate_details_snapshot = cls(
            ts=ts,
            details=details,
        )

        plate_details_snapshot.additional_properties = d
        return plate_details_snapshot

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
