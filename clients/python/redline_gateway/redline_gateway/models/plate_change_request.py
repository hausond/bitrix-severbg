from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="PlateChangeRequest")


@_attrs_define
class PlateChangeRequest:
    """
    Attributes:
        new_plate (str):  Example: B000BB00.
        group (int | Unset):  Default: 1. Example: 1.
        plate_color (int | Unset):  Default: 5. Example: 5.
        owner (str | Unset):  Default: ''. Example: Иванов И.И..
        phone (str | Unset):  Default: ''. Example: +7 900 000-00-00.
        place (str | Unset):  Default: ''. Example: 12.
        car_brand (str | Unset):  Default: ''.
        car_type (str | Unset):  Default: ''.
        remark (str | Unset):  Default: ''.
    """

    new_plate: str
    group: int | Unset = 1
    plate_color: int | Unset = 5
    owner: str | Unset = ""
    phone: str | Unset = ""
    place: str | Unset = ""
    car_brand: str | Unset = ""
    car_type: str | Unset = ""
    remark: str | Unset = ""
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        new_plate = self.new_plate

        group = self.group

        plate_color = self.plate_color

        owner = self.owner

        phone = self.phone

        place = self.place

        car_brand = self.car_brand

        car_type = self.car_type

        remark = self.remark

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "new_plate": new_plate,
            }
        )
        if group is not UNSET:
            field_dict["group"] = group
        if plate_color is not UNSET:
            field_dict["plate_color"] = plate_color
        if owner is not UNSET:
            field_dict["owner"] = owner
        if phone is not UNSET:
            field_dict["phone"] = phone
        if place is not UNSET:
            field_dict["place"] = place
        if car_brand is not UNSET:
            field_dict["car_brand"] = car_brand
        if car_type is not UNSET:
            field_dict["car_type"] = car_type
        if remark is not UNSET:
            field_dict["remark"] = remark

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        new_plate = d.pop("new_plate")

        group = d.pop("group", UNSET)

        plate_color = d.pop("plate_color", UNSET)

        owner = d.pop("owner", UNSET)

        phone = d.pop("phone", UNSET)

        place = d.pop("place", UNSET)

        car_brand = d.pop("car_brand", UNSET)

        car_type = d.pop("car_type", UNSET)

        remark = d.pop("remark", UNSET)

        plate_change_request = cls(
            new_plate=new_plate,
            group=group,
            plate_color=plate_color,
            owner=owner,
            phone=phone,
            place=place,
            car_brand=car_brand,
            car_type=car_type,
            remark=remark,
        )

        plate_change_request.additional_properties = d
        return plate_change_request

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
