from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.multifield import Multifield


T = TypeVar("T", bound="Contact")


@_attrs_define
class Contact:
    """Контакт CRM — ПДн.

    Attributes:
        id (int):
        emails (list[Multifield]):
        phones (list[Multifield]):
        name (str | Unset):
        second_name (str | Unset):
        last_name (str | Unset):
    """

    id: int
    emails: list[Multifield]
    phones: list[Multifield]
    name: str | Unset = UNSET
    second_name: str | Unset = UNSET
    last_name: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        emails = []
        for emails_item_data in self.emails:
            emails_item = emails_item_data.to_dict()
            emails.append(emails_item)

        phones = []
        for phones_item_data in self.phones:
            phones_item = phones_item_data.to_dict()
            phones.append(phones_item)

        name = self.name

        second_name = self.second_name

        last_name = self.last_name

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "emails": emails,
                "phones": phones,
            }
        )
        if name is not UNSET:
            field_dict["name"] = name
        if second_name is not UNSET:
            field_dict["second_name"] = second_name
        if last_name is not UNSET:
            field_dict["last_name"] = last_name

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.multifield import Multifield  # noqa: PLC0415

        d = dict(src_dict)
        id = d.pop("id")

        emails = []
        _emails = d.pop("emails")
        for emails_item_data in _emails:
            emails_item = Multifield.from_dict(emails_item_data)

            emails.append(emails_item)

        phones = []
        _phones = d.pop("phones")
        for phones_item_data in _phones:
            phones_item = Multifield.from_dict(phones_item_data)

            phones.append(phones_item)

        name = d.pop("name", UNSET)

        second_name = d.pop("second_name", UNSET)

        last_name = d.pop("last_name", UNSET)

        contact = cls(
            id=id,
            emails=emails,
            phones=phones,
            name=name,
            second_name=second_name,
            last_name=last_name,
        )

        contact.additional_properties = d
        return contact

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
