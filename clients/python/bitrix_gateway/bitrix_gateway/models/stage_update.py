from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define

T = TypeVar("T", bound="StageUpdate")


@_attrs_define
class StageUpdate:
    """
    Attributes:
        stage_id (str): Стадия сделки (`STATUS_ID` справочника стадий), например `C5:NEW`.
    """

    stage_id: str

    def to_dict(self) -> dict[str, Any]:
        stage_id = self.stage_id

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "stage_id": stage_id,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        stage_id = d.pop("stage_id")

        stage_update = cls(
            stage_id=stage_id,
        )

        return stage_update
