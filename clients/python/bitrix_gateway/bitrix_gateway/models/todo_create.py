from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define

from ..types import UNSET, Unset

T = TypeVar("T", bound="TodoCreate")


@_attrs_define
class TodoCreate:
    """
    Attributes:
        title (str):
        deadline (datetime.datetime):
        description (str | Unset):
        assignee_id (int | Unset): Ответственный; не задан — из политики вызывающего.
    """

    title: str
    deadline: datetime.datetime
    description: str | Unset = UNSET
    assignee_id: int | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        title = self.title

        deadline = self.deadline.isoformat()

        description = self.description

        assignee_id = self.assignee_id

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "title": title,
                "deadline": deadline,
            }
        )
        if description is not UNSET:
            field_dict["description"] = description
        if assignee_id is not UNSET:
            field_dict["assignee_id"] = assignee_id

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        title = d.pop("title")

        deadline = datetime.datetime.fromisoformat(d.pop("deadline"))

        description = d.pop("description", UNSET)

        assignee_id = d.pop("assignee_id", UNSET)

        todo_create = cls(
            title=title,
            deadline=deadline,
            description=description,
            assignee_id=assignee_id,
        )

        return todo_create
