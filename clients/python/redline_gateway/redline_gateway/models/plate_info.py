from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="PlateInfo")


@_attrs_define
class PlateInfo:
    """
    Attributes:
        plate (str):  Example: A000AA00.
        group (int):  Default: 1. Example: 1.
        plate_color (int):  Default: 5. Example: 5.
        color_name (str):  Example: Прочее.
        owner (str):  Default: ''. Example: 12 Иванов И.И..
        phone (str):  Default: ''. Example: +7 900 000-00-00.
        car_brand (str):  Default: ''.
        car_type (str):  Default: ''.
        remark (str):  Default: ''.
    """

    plate: str
    color_name: str
    group: int = 1
    plate_color: int = 5
    owner: str = ""
    phone: str = ""
    car_brand: str = ""
    car_type: str = ""
    remark: str = ""
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        plate = self.plate

        group = self.group

        plate_color = self.plate_color

        color_name = self.color_name

        owner = self.owner

        phone = self.phone

        car_brand = self.car_brand

        car_type = self.car_type

        remark = self.remark

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "plate": plate,
                "group": group,
                "plate_color": plate_color,
                "color_name": color_name,
                "owner": owner,
                "phone": phone,
                "car_brand": car_brand,
                "car_type": car_type,
                "remark": remark,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        plate = d.pop("plate")

        group = d.pop("group")

        plate_color = d.pop("plate_color")

        color_name = d.pop("color_name")

        owner = d.pop("owner")

        phone = d.pop("phone")

        car_brand = d.pop("car_brand")

        car_type = d.pop("car_type")

        remark = d.pop("remark")

        plate_info = cls(
            plate=plate,
            group=group,
            plate_color=plate_color,
            color_name=color_name,
            owner=owner,
            phone=phone,
            car_brand=car_brand,
            car_type=car_type,
            remark=remark,
        )

        plate_info.additional_properties = d
        return plate_info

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
