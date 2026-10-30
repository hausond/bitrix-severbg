from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="PlateDetailsRequest")


@_attrs_define
class PlateDetailsRequest:
    """
    Attributes:
        plate_ids (list[str]):  Example: ['A000AA00', 'B000BB00'].
        group (int | Unset):  Default: 1. Example: 1.
    """

    plate_ids: list[str]
    group: int | Unset = 1
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        plate_ids = self.plate_ids

        group = self.group

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "plate_ids": plate_ids,
            }
        )
        if group is not UNSET:
            field_dict["group"] = group

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        plate_ids = cast(list[str], d.pop("plate_ids"))

        group = d.pop("group", UNSET)

        plate_details_request = cls(
            plate_ids=plate_ids,
            group=group,
        )

        plate_details_request.additional_properties = d
        return plate_details_request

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
