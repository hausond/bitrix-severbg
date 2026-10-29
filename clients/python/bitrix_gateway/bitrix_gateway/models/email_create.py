from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define

T = TypeVar("T", bound="EmailCreate")


@_attrs_define
class EmailCreate:
    """Письмо контакту сделки. Все поля — ПДн или пароль, не логируются.

    Attributes:
        contact_id (int): Получатель — контакт этой сделки.
        to (str): Адрес получателя (один из email контакта).
        subject (str):
        html (str): Текст письма в HTML.
    """

    contact_id: int
    to: str
    subject: str
    html: str

    def to_dict(self) -> dict[str, Any]:
        contact_id = self.contact_id

        to = self.to

        subject = self.subject

        html = self.html

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "contact_id": contact_id,
                "to": to,
                "subject": subject,
                "html": html,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        contact_id = d.pop("contact_id")

        to = d.pop("to")

        subject = d.pop("subject")

        html = d.pop("html")

        email_create = cls(
            contact_id=contact_id,
            to=to,
            subject=subject,
            html=html,
        )

        return email_create
