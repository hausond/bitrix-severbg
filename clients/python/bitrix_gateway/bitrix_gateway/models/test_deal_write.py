from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.test_deal_write_fields import TestDealWriteFields
    from ..models.test_deal_write_files import TestDealWriteFiles


T = TypeVar("T", bound="TestDealWrite")


@_attrs_define
class TestDealWrite:
    """Поля тестовой сделки (`UF_CRM_*` и стандартные в camelCase) и файлы файловых полей.

    Attributes:
        fields (TestDealWriteFields):
        files (TestDealWriteFiles | Unset): Код файлового UF-поля → файлы.
    """

    fields: TestDealWriteFields
    files: TestDealWriteFiles | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        fields = self.fields.to_dict()

        files: dict[str, Any] | Unset = UNSET
        if not isinstance(self.files, Unset):
            files = self.files.to_dict()

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "fields": fields,
            }
        )
        if files is not UNSET:
            field_dict["files"] = files

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.test_deal_write_fields import TestDealWriteFields  # noqa: PLC0415
        from ..models.test_deal_write_files import TestDealWriteFiles  # noqa: PLC0415

        d = dict(src_dict)
        fields = TestDealWriteFields.from_dict(d.pop("fields"))

        _files = d.pop("files", UNSET)
        files: TestDealWriteFiles | Unset
        if isinstance(_files, Unset):
            files = UNSET
        else:
            files = TestDealWriteFiles.from_dict(_files)

        test_deal_write = cls(
            fields=fields,
            files=files,
        )

        return test_deal_write
