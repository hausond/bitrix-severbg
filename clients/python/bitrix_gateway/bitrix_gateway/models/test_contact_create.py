from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define

from ..types import UNSET, Unset

T = TypeVar("T", bound="TestContactCreate")


@_attrs_define
class TestContactCreate:
    """Тестовый контакт (только выдуманные данные).

    Attributes:
        name (str):
        last_name (str):
        email (str):
        second_name (str | Unset):
        comment (str | Unset):
        assignee_id (int | Unset):
    """

    name: str
    last_name: str
    email: str
    second_name: str | Unset = UNSET
    comment: str | Unset = UNSET
    assignee_id: int | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        last_name = self.last_name

        email = self.email

        second_name = self.second_name

        comment = self.comment

        assignee_id = self.assignee_id

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "name": name,
                "last_name": last_name,
                "email": email,
            }
        )
        if second_name is not UNSET:
            field_dict["second_name"] = second_name
        if comment is not UNSET:
            field_dict["comment"] = comment
        if assignee_id is not UNSET:
            field_dict["assignee_id"] = assignee_id

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        last_name = d.pop("last_name")

        email = d.pop("email")

        second_name = d.pop("second_name", UNSET)

        comment = d.pop("comment", UNSET)

        assignee_id = d.pop("assignee_id", UNSET)

        test_contact_create = cls(
            name=name,
            last_name=last_name,
            email=email,
            second_name=second_name,
            comment=comment,
            assignee_id=assignee_id,
        )

        return test_contact_create
