from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="PlateOperationResult")


@_attrs_define
class PlateOperationResult:
    """
    Attributes:
        ok (bool):
        result (str): `ok`, `error`, `review`.
        message (str):
        plate (str | Unset):
        new_plate (str | Unset):
        camera_id (str | Unset):
    """

    ok: bool
    result: str
    message: str
    plate: str | Unset = UNSET
    new_plate: str | Unset = UNSET
    camera_id: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        ok = self.ok

        result = self.result

        message = self.message

        plate = self.plate

        new_plate = self.new_plate

        camera_id = self.camera_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "ok": ok,
                "result": result,
                "message": message,
            }
        )
        if plate is not UNSET:
            field_dict["plate"] = plate
        if new_plate is not UNSET:
            field_dict["new_plate"] = new_plate
        if camera_id is not UNSET:
            field_dict["camera_id"] = camera_id

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        ok = d.pop("ok")

        result = d.pop("result")

        message = d.pop("message")

        plate = d.pop("plate", UNSET)

        new_plate = d.pop("new_plate", UNSET)

        camera_id = d.pop("camera_id", UNSET)

        plate_operation_result = cls(
            ok=ok,
            result=result,
            message=message,
            plate=plate,
            new_plate=new_plate,
            camera_id=camera_id,
        )

        plate_operation_result.additional_properties = d
        return plate_operation_result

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
