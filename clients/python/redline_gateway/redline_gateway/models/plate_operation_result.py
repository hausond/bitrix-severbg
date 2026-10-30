from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.plate_operation_result_operation import PlateOperationResultOperation

T = TypeVar("T", bound="PlateOperationResult")


@_attrs_define
class PlateOperationResult:
    """
    Attributes:
        camera_id (str):  Example: cam-mkr17-1.
        operation (PlateOperationResultOperation):  Example: add.
        plate (str):  Example: A000AA00.
        new_plate (None | str):
        group (int):  Example: 1.
        result (str):  Example: ok.
        message (str):  Example: добавлен A000AA00.
    """

    camera_id: str
    operation: PlateOperationResultOperation
    plate: str
    new_plate: None | str
    group: int
    result: str
    message: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        camera_id = self.camera_id

        operation = self.operation.value

        plate = self.plate

        new_plate: None | str
        new_plate = self.new_plate

        group = self.group

        result = self.result

        message = self.message

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "camera_id": camera_id,
                "operation": operation,
                "plate": plate,
                "new_plate": new_plate,
                "group": group,
                "result": result,
                "message": message,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        camera_id = d.pop("camera_id")

        operation = PlateOperationResultOperation(d.pop("operation"))

        plate = d.pop("plate")

        def _parse_new_plate(data: object) -> None | str:
            if data is None:
                return data
            return cast(None | str, data)

        new_plate = _parse_new_plate(d.pop("new_plate"))

        group = d.pop("group")

        result = d.pop("result")

        message = d.pop("message")

        plate_operation_result = cls(
            camera_id=camera_id,
            operation=operation,
            plate=plate,
            new_plate=new_plate,
            group=group,
            result=result,
            message=message,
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
