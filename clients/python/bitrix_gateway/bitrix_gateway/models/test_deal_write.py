from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.test_deal_write_fields import TestDealWriteFields
    from ..models.test_deal_write_files import TestDealWriteFiles
    from ..models.test_file_copy import TestFileCopy


T = TypeVar("T", bound="TestDealWrite")


@_attrs_define
class TestDealWrite:
    """Поля тестовой сделки (`UF_CRM_*` и стандартные в camelCase), выдуманные файлы файловых полей и копии
    документов из сделок-источников. Файлы `files` и `copy_files` одного поля складываются.

        Attributes:
            fields (TestDealWriteFields):
            files (TestDealWriteFiles | Unset): Код файлового UF-поля → выдуманные файлы.
            copy_files (list[TestFileCopy] | Unset): Копии файлов из сделок `BITRIX_GW_TEST_SOURCE_DEALS` (копирует шлюз).
    """

    fields: TestDealWriteFields
    files: TestDealWriteFiles | Unset = UNSET
    copy_files: list[TestFileCopy] | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        fields = self.fields.to_dict()

        files: dict[str, Any] | Unset = UNSET
        if not isinstance(self.files, Unset):
            files = self.files.to_dict()

        copy_files: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.copy_files, Unset):
            copy_files = []
            for copy_files_item_data in self.copy_files:
                copy_files_item = copy_files_item_data.to_dict()
                copy_files.append(copy_files_item)

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "fields": fields,
            }
        )
        if files is not UNSET:
            field_dict["files"] = files
        if copy_files is not UNSET:
            field_dict["copy_files"] = copy_files

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.test_deal_write_fields import TestDealWriteFields  # noqa: PLC0415
        from ..models.test_deal_write_files import TestDealWriteFiles  # noqa: PLC0415
        from ..models.test_file_copy import TestFileCopy  # noqa: PLC0415

        d = dict(src_dict)
        fields = TestDealWriteFields.from_dict(d.pop("fields"))

        _files = d.pop("files", UNSET)
        files: TestDealWriteFiles | Unset
        if isinstance(_files, Unset):
            files = UNSET
        else:
            files = TestDealWriteFiles.from_dict(_files)

        _copy_files = d.pop("copy_files", UNSET)
        copy_files: list[TestFileCopy] | Unset = UNSET
        if _copy_files is not UNSET:
            copy_files = []
            for copy_files_item_data in _copy_files:
                copy_files_item = TestFileCopy.from_dict(copy_files_item_data)

                copy_files.append(copy_files_item)

        test_deal_write = cls(
            fields=fields,
            files=files,
            copy_files=copy_files,
        )

        return test_deal_write
