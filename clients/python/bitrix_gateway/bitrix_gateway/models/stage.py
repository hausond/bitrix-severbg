from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.stage_semantics import StageSemantics

T = TypeVar("T", bound="Stage")


@_attrs_define
class Stage:
    """Стадия сделки из справочника `crm.status`.

    Attributes:
        stage_id (str): Стадия сделки (`STATUS_ID` справочника стадий), например `C5:NEW`.
        name (str):
        sort (int):
        semantics (StageSemantics): Смысл стадии: в работе (`SEMANTICS` пусто), успех (`S`), провал (`F`).
        category_id (int):
    """

    stage_id: str
    name: str
    sort: int
    semantics: StageSemantics
    category_id: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        stage_id = self.stage_id

        name = self.name

        sort = self.sort

        semantics = self.semantics.value

        category_id = self.category_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "stage_id": stage_id,
                "name": name,
                "sort": sort,
                "semantics": semantics,
                "category_id": category_id,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        stage_id = d.pop("stage_id")

        name = d.pop("name")

        sort = d.pop("sort")

        semantics = StageSemantics(d.pop("semantics"))

        category_id = d.pop("category_id")

        stage = cls(
            stage_id=stage_id,
            name=name,
            sort=sort,
            semantics=semantics,
            category_id=category_id,
        )

        stage.additional_properties = d
        return stage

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
