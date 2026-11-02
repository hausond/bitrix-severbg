from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define

from ..types import UNSET, Unset

T = TypeVar("T", bound="TestContactCreate")


@_attrs_define
class TestContactCreate:
    """Тестовый контакт. ФИО — либо выдуманное (`name` и `last_name` обязательны), либо копия ФИО первого контакта
    сделки из `BITRIX_GW_TEST_SOURCE_DEALS` (`copy_name_from_deal_id`, тогда `name`, `second_name`, `last_name`
    не передаются). Email и комментарий — только выдуманные.

        Attributes:
            email (str):
            copy_name_from_deal_id (int | Unset): Сделка-источник из `BITRIX_GW_TEST_SOURCE_DEALS`, с первого контакта
                которой шлюз копирует ФИО.
            name (str | Unset):
            second_name (str | Unset):
            last_name (str | Unset):
            comment (str | Unset):
            assignee_id (int | Unset):
    """

    email: str
    copy_name_from_deal_id: int | Unset = UNSET
    name: str | Unset = UNSET
    second_name: str | Unset = UNSET
    last_name: str | Unset = UNSET
    comment: str | Unset = UNSET
    assignee_id: int | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        email = self.email

        copy_name_from_deal_id = self.copy_name_from_deal_id

        name = self.name

        second_name = self.second_name

        last_name = self.last_name

        comment = self.comment

        assignee_id = self.assignee_id

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "email": email,
            }
        )
        if copy_name_from_deal_id is not UNSET:
            field_dict["copy_name_from_deal_id"] = copy_name_from_deal_id
        if name is not UNSET:
            field_dict["name"] = name
        if second_name is not UNSET:
            field_dict["second_name"] = second_name
        if last_name is not UNSET:
            field_dict["last_name"] = last_name
        if comment is not UNSET:
            field_dict["comment"] = comment
        if assignee_id is not UNSET:
            field_dict["assignee_id"] = assignee_id

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        email = d.pop("email")

        copy_name_from_deal_id = d.pop("copy_name_from_deal_id", UNSET)

        name = d.pop("name", UNSET)

        second_name = d.pop("second_name", UNSET)

        last_name = d.pop("last_name", UNSET)

        comment = d.pop("comment", UNSET)

        assignee_id = d.pop("assignee_id", UNSET)

        test_contact_create = cls(
            email=email,
            copy_name_from_deal_id=copy_name_from_deal_id,
            name=name,
            second_name=second_name,
            last_name=last_name,
            comment=comment,
            assignee_id=assignee_id,
        )

        return test_contact_create
