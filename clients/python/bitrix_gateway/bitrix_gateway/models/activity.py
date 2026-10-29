from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.activity_description_type import ActivityDescriptionType
from ..models.activity_direction import ActivityDirection
from ..types import UNSET, Unset

T = TypeVar("T", bound="Activity")


@_attrs_define
class Activity:
    """Дело CRM. Тема, текст, отправитель и получатели — ПДн жильцов (в письме о доступе — пароль):
    не выводить без обезличивания.

        Attributes:
            id (int):
            deal_id (int):
            type_id (int): Тип дела (`TYPE_ID`; 4 — письмо).
            completed (bool):
            created_at (datetime.datetime):
            provider_id (str | Unset): Провайдер дела (`PROVIDER_ID`).
            direction (ActivityDirection | Unset): Направление (`DIRECTION`: 1 — входящее, 2 — исходящее).
            subject (str | Unset):
            description (str | Unset):
            description_type (ActivityDescriptionType | Unset):
            from_ (str | Unset): Адрес отправителя письма.
            from_raw (str | Unset): Отправитель как записан порталом (`MESSAGE_FROM` или `EMAIL_META.from`).
            to (list[str] | Unset): Адреса получателей (`COMMUNICATIONS`).
            author_id (int | Unset):
            assignee_id (int | Unset): Ответственный (`RESPONSIBLE_ID`).
    """

    id: int
    deal_id: int
    type_id: int
    completed: bool
    created_at: datetime.datetime
    provider_id: str | Unset = UNSET
    direction: ActivityDirection | Unset = UNSET
    subject: str | Unset = UNSET
    description: str | Unset = UNSET
    description_type: ActivityDescriptionType | Unset = UNSET
    from_: str | Unset = UNSET
    from_raw: str | Unset = UNSET
    to: list[str] | Unset = UNSET
    author_id: int | Unset = UNSET
    assignee_id: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        deal_id = self.deal_id

        type_id = self.type_id

        completed = self.completed

        created_at = self.created_at.isoformat()

        provider_id = self.provider_id

        direction: str | Unset = UNSET
        if not isinstance(self.direction, Unset):
            direction = self.direction.value

        subject = self.subject

        description = self.description

        description_type: str | Unset = UNSET
        if not isinstance(self.description_type, Unset):
            description_type = self.description_type.value

        from_ = self.from_

        from_raw = self.from_raw

        to: list[str] | Unset = UNSET
        if not isinstance(self.to, Unset):
            to = self.to

        author_id = self.author_id

        assignee_id = self.assignee_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "deal_id": deal_id,
                "type_id": type_id,
                "completed": completed,
                "created_at": created_at,
            }
        )
        if provider_id is not UNSET:
            field_dict["provider_id"] = provider_id
        if direction is not UNSET:
            field_dict["direction"] = direction
        if subject is not UNSET:
            field_dict["subject"] = subject
        if description is not UNSET:
            field_dict["description"] = description
        if description_type is not UNSET:
            field_dict["description_type"] = description_type
        if from_ is not UNSET:
            field_dict["from"] = from_
        if from_raw is not UNSET:
            field_dict["from_raw"] = from_raw
        if to is not UNSET:
            field_dict["to"] = to
        if author_id is not UNSET:
            field_dict["author_id"] = author_id
        if assignee_id is not UNSET:
            field_dict["assignee_id"] = assignee_id

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        deal_id = d.pop("deal_id")

        type_id = d.pop("type_id")

        completed = d.pop("completed")

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        provider_id = d.pop("provider_id", UNSET)

        _direction = d.pop("direction", UNSET)
        direction: ActivityDirection | Unset
        if isinstance(_direction, Unset):
            direction = UNSET
        else:
            direction = ActivityDirection(_direction)

        subject = d.pop("subject", UNSET)

        description = d.pop("description", UNSET)

        _description_type = d.pop("description_type", UNSET)
        description_type: ActivityDescriptionType | Unset
        if isinstance(_description_type, Unset):
            description_type = UNSET
        else:
            description_type = ActivityDescriptionType(_description_type)

        from_ = d.pop("from", UNSET)

        from_raw = d.pop("from_raw", UNSET)

        to = cast(list[str], d.pop("to", UNSET))

        author_id = d.pop("author_id", UNSET)

        assignee_id = d.pop("assignee_id", UNSET)

        activity = cls(
            id=id,
            deal_id=deal_id,
            type_id=type_id,
            completed=completed,
            created_at=created_at,
            provider_id=provider_id,
            direction=direction,
            subject=subject,
            description=description,
            description_type=description_type,
            from_=from_,
            from_raw=from_raw,
            to=to,
            author_id=author_id,
            assignee_id=assignee_id,
        )

        activity.additional_properties = d
        return activity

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
