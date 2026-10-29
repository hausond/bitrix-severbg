from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.deal_fields import DealFields
    from ..models.file_ref import FileRef


T = TypeVar("T", bound="Deal")


@_attrs_define
class Deal:
    """Сделка. Основные поля разобраны; все поля портала — в `fields` (ключи — коды из `/v1/deal-fields`,
    UF-поля — `UF_CRM_*`, стандартные — camelCase, значения — как отдаёт портал, время — со смещением).
    Значения файловых полей в `fields` заменены списком `[{"id": …}]`; те же файлы — в `files`.
    Поля сделки содержат ПДн жильцов — не выводить.

        Attributes:
            id (int):
            title (str):
            category_id (int):
            stage_id (str): Стадия сделки (`STATUS_ID` справочника стадий), например `C5:NEW`.
            created_at (datetime.datetime): Время создания (UTC).
            contact_ids (list[int]): Контакты сделки (`contactIds`, а также устаревшее `contactId`), без повторов.
            files (list[FileRef]):
            fields (DealFields): Все запрошенные поля сделки с произвольными ключами.
            assignee_id (int | Unset): Ответственный (`assignedById`); нет — поле отсутствует.
            moved_at (datetime.datetime | Unset): Время последней смены стадии (UTC); нет — поле отсутствует.
    """

    id: int
    title: str
    category_id: int
    stage_id: str
    created_at: datetime.datetime
    contact_ids: list[int]
    files: list[FileRef]
    fields: DealFields
    assignee_id: int | Unset = UNSET
    moved_at: datetime.datetime | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        title = self.title

        category_id = self.category_id

        stage_id = self.stage_id

        created_at = self.created_at.isoformat()

        contact_ids = self.contact_ids

        files = []
        for files_item_data in self.files:
            files_item = files_item_data.to_dict()
            files.append(files_item)

        fields = self.fields.to_dict()

        assignee_id = self.assignee_id

        moved_at: str | Unset = UNSET
        if not isinstance(self.moved_at, Unset):
            moved_at = self.moved_at.isoformat()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "title": title,
                "category_id": category_id,
                "stage_id": stage_id,
                "created_at": created_at,
                "contact_ids": contact_ids,
                "files": files,
                "fields": fields,
            }
        )
        if assignee_id is not UNSET:
            field_dict["assignee_id"] = assignee_id
        if moved_at is not UNSET:
            field_dict["moved_at"] = moved_at

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.deal_fields import DealFields  # noqa: PLC0415
        from ..models.file_ref import FileRef  # noqa: PLC0415

        d = dict(src_dict)
        id = d.pop("id")

        title = d.pop("title")

        category_id = d.pop("category_id")

        stage_id = d.pop("stage_id")

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        contact_ids = cast(list[int], d.pop("contact_ids"))

        files = []
        _files = d.pop("files")
        for files_item_data in _files:
            files_item = FileRef.from_dict(files_item_data)

            files.append(files_item)

        fields = DealFields.from_dict(d.pop("fields"))

        assignee_id = d.pop("assignee_id", UNSET)

        _moved_at = d.pop("moved_at", UNSET)
        moved_at: datetime.datetime | Unset
        if isinstance(_moved_at, Unset):
            moved_at = UNSET
        else:
            moved_at = datetime.datetime.fromisoformat(_moved_at)

        deal = cls(
            id=id,
            title=title,
            category_id=category_id,
            stage_id=stage_id,
            created_at=created_at,
            contact_ids=contact_ids,
            files=files,
            fields=fields,
            assignee_id=assignee_id,
            moved_at=moved_at,
        )

        deal.additional_properties = d
        return deal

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
