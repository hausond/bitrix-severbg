from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="StageMove")


@_attrs_define
class StageMove:
    """Переход сделки на стадию.

    Attributes:
        deal_id (int):
        stage_id (str): Стадия сделки (`STATUS_ID` справочника стадий), например `C5:NEW`.
        moved_at (datetime.datetime):
    """

    deal_id: int
    stage_id: str
    moved_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        deal_id = self.deal_id

        stage_id = self.stage_id

        moved_at = self.moved_at.isoformat()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "deal_id": deal_id,
                "stage_id": stage_id,
                "moved_at": moved_at,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        deal_id = d.pop("deal_id")

        stage_id = d.pop("stage_id")

        moved_at = datetime.datetime.fromisoformat(d.pop("moved_at"))

        stage_move = cls(
            deal_id=deal_id,
            stage_id=stage_id,
            moved_at=moved_at,
        )

        stage_move.additional_properties = d
        return stage_move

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
