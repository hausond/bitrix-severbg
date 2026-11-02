from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define

from ..types import UNSET, Unset

T = TypeVar("T", bound="TestFileCopy")


@_attrs_define
class TestFileCopy:
    """Копия файлов из файлового поля сделки-источника в файловое поле тестовой сделки. Источник — только сделка
    из списка `BITRIX_GW_TEST_SOURCE_DEALS` (иначе `403 forbidden_by_guard`). Файлы получают имена
    `<name_prefix>-<N>.<расширение>`; исходные имена (в них бывают ФИО) не используются и не логируются.

        Attributes:
            field (str): Файловое UF-поле тестовой сделки.
            source_deal_id (int): Сделка-источник из `BITRIX_GW_TEST_SOURCE_DEALS`.
            source_field (str | Unset): Файловое поле сделки-источника; нет — то же, что `field`.
            name_prefix (str | Unset): Начало имени файла; нет — `file`.
    """

    field: str
    source_deal_id: int
    source_field: str | Unset = UNSET
    name_prefix: str | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        field = self.field

        source_deal_id = self.source_deal_id

        source_field = self.source_field

        name_prefix = self.name_prefix

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "field": field,
                "source_deal_id": source_deal_id,
            }
        )
        if source_field is not UNSET:
            field_dict["source_field"] = source_field
        if name_prefix is not UNSET:
            field_dict["name_prefix"] = name_prefix

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        field = d.pop("field")

        source_deal_id = d.pop("source_deal_id")

        source_field = d.pop("source_field", UNSET)

        name_prefix = d.pop("name_prefix", UNSET)

        test_file_copy = cls(
            field=field,
            source_deal_id=source_deal_id,
            source_field=source_field,
            name_prefix=name_prefix,
        )

        return test_file_copy
