from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.plate_operation_request_op import PlateOperationRequestOp
from ..types import UNSET, Unset

T = TypeVar("T", bound="PlateOperationRequest")


@_attrs_define
class PlateOperationRequest:
    """
    Attributes:
        camera_id (str):
        op (PlateOperationRequestOp):
        plate (str):
        new_plate (str | Unset): Новый номер (`change`).
        place (str | Unset):
        owner (str | Unset):
        phone (str | Unset):
    """

    camera_id: str
    op: PlateOperationRequestOp
    plate: str
    new_plate: str | Unset = UNSET
    place: str | Unset = UNSET
    owner: str | Unset = UNSET
    phone: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        camera_id = self.camera_id

        op = self.op.value

        plate = self.plate

        new_plate = self.new_plate

        place = self.place

        owner = self.owner

        phone = self.phone

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "camera_id": camera_id,
                "op": op,
                "plate": plate,
            }
        )
        if new_plate is not UNSET:
            field_dict["new_plate"] = new_plate
        if place is not UNSET:
            field_dict["place"] = place
        if owner is not UNSET:
            field_dict["owner"] = owner
        if phone is not UNSET:
            field_dict["phone"] = phone

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        camera_id = d.pop("camera_id")

        op = PlateOperationRequestOp(d.pop("op"))

        plate = d.pop("plate")

        new_plate = d.pop("new_plate", UNSET)

        place = d.pop("place", UNSET)

        owner = d.pop("owner", UNSET)

        phone = d.pop("phone", UNSET)

        plate_operation_request = cls(
            camera_id=camera_id,
            op=op,
            plate=plate,
            new_plate=new_plate,
            place=place,
            owner=owner,
            phone=phone,
        )

        plate_operation_request.additional_properties = d
        return plate_operation_request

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
