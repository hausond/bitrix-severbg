from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.field_meta_items import FieldMetaItems


T = TypeVar("T", bound="FieldMeta")


@_attrs_define
class FieldMeta:
    """Описание поля сделки из `crm.item.fields`.

    Attributes:
        code (str): Ключ поля в `Deal.fields` (`title`, `stageId`, `UF_CRM_…`).
        upper_name (str): Имя в верхнем регистре (`TITLE`, `STAGE_ID`, `UF_CRM_…`).
        type_ (str): Тип поля портала (`string`, `integer`, `crm_status`, `enumeration`, `file`, `user`, …).
        title (str):
        is_multiple (bool):
        is_required (bool):
        is_read_only (bool):
        list_label (str | Unset): Подпись в списке (у UF-полей, если портал её вернул).
        form_label (str | Unset): Подпись в форме (у UF-полей, если портал её вернул).
        status_type (str | Unset): Справочник для полей типа `crm_status`.
        items (FieldMetaItems | Unset): Варианты списка (`enumeration`): идентификатор варианта → значение.
    """

    code: str
    upper_name: str
    type_: str
    title: str
    is_multiple: bool
    is_required: bool
    is_read_only: bool
    list_label: str | Unset = UNSET
    form_label: str | Unset = UNSET
    status_type: str | Unset = UNSET
    items: FieldMetaItems | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        code = self.code

        upper_name = self.upper_name

        type_ = self.type_

        title = self.title

        is_multiple = self.is_multiple

        is_required = self.is_required

        is_read_only = self.is_read_only

        list_label = self.list_label

        form_label = self.form_label

        status_type = self.status_type

        items: dict[str, Any] | Unset = UNSET
        if not isinstance(self.items, Unset):
            items = self.items.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "code": code,
                "upper_name": upper_name,
                "type": type_,
                "title": title,
                "is_multiple": is_multiple,
                "is_required": is_required,
                "is_read_only": is_read_only,
            }
        )
        if list_label is not UNSET:
            field_dict["list_label"] = list_label
        if form_label is not UNSET:
            field_dict["form_label"] = form_label
        if status_type is not UNSET:
            field_dict["status_type"] = status_type
        if items is not UNSET:
            field_dict["items"] = items

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.field_meta_items import FieldMetaItems  # noqa: PLC0415

        d = dict(src_dict)
        code = d.pop("code")

        upper_name = d.pop("upper_name")

        type_ = d.pop("type")

        title = d.pop("title")

        is_multiple = d.pop("is_multiple")

        is_required = d.pop("is_required")

        is_read_only = d.pop("is_read_only")

        list_label = d.pop("list_label", UNSET)

        form_label = d.pop("form_label", UNSET)

        status_type = d.pop("status_type", UNSET)

        _items = d.pop("items", UNSET)
        items: FieldMetaItems | Unset
        if isinstance(_items, Unset):
            items = UNSET
        else:
            items = FieldMetaItems.from_dict(_items)

        field_meta = cls(
            code=code,
            upper_name=upper_name,
            type_=type_,
            title=title,
            is_multiple=is_multiple,
            is_required=is_required,
            is_read_only=is_read_only,
            list_label=list_label,
            form_label=form_label,
            status_type=status_type,
            items=items,
        )

        field_meta.additional_properties = d
        return field_meta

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
