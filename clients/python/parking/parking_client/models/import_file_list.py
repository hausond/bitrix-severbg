from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.import_file import ImportFile


T = TypeVar("T", bound="ImportFileList")


@_attrs_define
class ImportFileList:
    """
    Attributes:
        dir_ (str):
        items (list[ImportFile]):
    """

    dir_: str
    items: list[ImportFile]
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        dir_ = self.dir_

        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "dir": dir_,
                "items": items,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.import_file import ImportFile  # noqa: PLC0415

        d = dict(src_dict)
        dir_ = d.pop("dir")

        items = []
        _items = d.pop("items")
        for items_item_data in _items:
            items_item = ImportFile.from_dict(items_item_data)

            items.append(items_item)

        import_file_list = cls(
            dir_=dir_,
            items=items,
        )

        import_file_list.additional_properties = d
        return import_file_list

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
