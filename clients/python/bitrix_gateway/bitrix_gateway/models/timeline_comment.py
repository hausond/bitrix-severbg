from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="TimelineComment")


@_attrs_define
class TimelineComment:
    """
    Attributes:
        timeline_comment_id (int):
        deal_id (int):
    """

    timeline_comment_id: int
    deal_id: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        timeline_comment_id = self.timeline_comment_id

        deal_id = self.deal_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "timeline_comment_id": timeline_comment_id,
                "deal_id": deal_id,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        timeline_comment_id = d.pop("timeline_comment_id")

        deal_id = d.pop("deal_id")

        timeline_comment = cls(
            timeline_comment_id=timeline_comment_id,
            deal_id=deal_id,
        )

        timeline_comment.additional_properties = d
        return timeline_comment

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
