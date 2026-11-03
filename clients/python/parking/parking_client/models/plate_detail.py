from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="PlateDetail")


@_attrs_define
class PlateDetail:
    """Запись белого списка камеры (`AddedPlates/GetById`); ФИО и телефон — ПДн.

    Attributes:
        id (str):
        owner (str | Unset):
        phone (str | Unset):
        plate_color (int | Unset):
        color (str | Unset):
        grp_id (int | Unset):
        car_type (Any | Unset):
        car_brand (Any | Unset):
        remark (str | Unset):
    """

    id: str
    owner: str | Unset = UNSET
    phone: str | Unset = UNSET
    plate_color: int | Unset = UNSET
    color: str | Unset = UNSET
    grp_id: int | Unset = UNSET
    car_type: Any | Unset = UNSET
    car_brand: Any | Unset = UNSET
    remark: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        owner = self.owner

        phone = self.phone

        plate_color = self.plate_color

        color = self.color

        grp_id = self.grp_id

        car_type = self.car_type

        car_brand = self.car_brand

        remark = self.remark

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "Id": id,
            }
        )
        if owner is not UNSET:
            field_dict["Owner"] = owner
        if phone is not UNSET:
            field_dict["Phone"] = phone
        if plate_color is not UNSET:
            field_dict["PlateColor"] = plate_color
        if color is not UNSET:
            field_dict["Color"] = color
        if grp_id is not UNSET:
            field_dict["GrpId"] = grp_id
        if car_type is not UNSET:
            field_dict["CarType"] = car_type
        if car_brand is not UNSET:
            field_dict["CarBrand"] = car_brand
        if remark is not UNSET:
            field_dict["Remark"] = remark

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("Id")

        owner = d.pop("Owner", UNSET)

        phone = d.pop("Phone", UNSET)

        plate_color = d.pop("PlateColor", UNSET)

        color = d.pop("Color", UNSET)

        grp_id = d.pop("GrpId", UNSET)

        car_type = d.pop("CarType", UNSET)

        car_brand = d.pop("CarBrand", UNSET)

        remark = d.pop("Remark", UNSET)

        plate_detail = cls(
            id=id,
            owner=owner,
            phone=phone,
            plate_color=plate_color,
            color=color,
            grp_id=grp_id,
            car_type=car_type,
            car_brand=car_brand,
            remark=remark,
        )

        plate_detail.additional_properties = d
        return plate_detail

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
