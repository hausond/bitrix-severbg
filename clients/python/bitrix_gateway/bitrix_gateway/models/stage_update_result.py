from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="StageUpdateResult")


@_attrs_define
class StageUpdateResult:
    """
    Attributes:
        deal_id (int):
        stage_id (str): Стадия сделки (`STATUS_ID` справочника стадий), например `C5:NEW`.
        verified_after_error (bool): Ответ портала был неоднозначным, целевая стадия подтверждена чтением сделки.
    """

    deal_id: int
    stage_id: str
    verified_after_error: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        deal_id = self.deal_id

        stage_id = self.stage_id

        verified_after_error = self.verified_after_error

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "deal_id": deal_id,
                "stage_id": stage_id,
                "verified_after_error": verified_after_error,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        deal_id = d.pop("deal_id")

        stage_id = d.pop("stage_id")

        verified_after_error = d.pop("verified_after_error")

        stage_update_result = cls(
            deal_id=deal_id,
            stage_id=stage_id,
            verified_after_error=verified_after_error,
        )

        stage_update_result.additional_properties = d
        return stage_update_result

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
