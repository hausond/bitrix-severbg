from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define

T = TypeVar("T", bound="UploadFile")


@_attrs_define
class UploadFile:
    """Файл для файлового UF-поля тестовой сделки (только выдуманный).

    Attributes:
        name (str):
        content_base64 (str):
    """

    name: str
    content_base64: str

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        content_base64 = self.content_base64

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "name": name,
                "content_base64": content_base64,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        content_base64 = d.pop("content_base64")

        upload_file = cls(
            name=name,
            content_base64=content_base64,
        )

        return upload_file
