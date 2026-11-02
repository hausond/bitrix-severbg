from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="CycleInfo")


@_attrs_define
class CycleInfo:
    """Последний цикл обработки.

    Attributes:
        started_at (datetime.datetime):
        finished_at (datetime.datetime | Unset): Нет — цикл ещё идёт.
        duration_ms (int | Unset): Длительность, мс; нет — цикл ещё идёт.
        processed (int | Unset): Сколько заявок обработано в цикле.
        error (str | Unset): Ошибка цикла (без ПДн); нет — без ошибок.
    """

    started_at: datetime.datetime
    finished_at: datetime.datetime | Unset = UNSET
    duration_ms: int | Unset = UNSET
    processed: int | Unset = UNSET
    error: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        started_at = self.started_at.isoformat()

        finished_at: str | Unset = UNSET
        if not isinstance(self.finished_at, Unset):
            finished_at = self.finished_at.isoformat()

        duration_ms = self.duration_ms

        processed = self.processed

        error = self.error

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "started_at": started_at,
            }
        )
        if finished_at is not UNSET:
            field_dict["finished_at"] = finished_at
        if duration_ms is not UNSET:
            field_dict["duration_ms"] = duration_ms
        if processed is not UNSET:
            field_dict["processed"] = processed
        if error is not UNSET:
            field_dict["error"] = error

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        started_at = datetime.datetime.fromisoformat(d.pop("started_at"))

        _finished_at = d.pop("finished_at", UNSET)
        finished_at: datetime.datetime | Unset
        if isinstance(_finished_at, Unset):
            finished_at = UNSET
        else:
            finished_at = datetime.datetime.fromisoformat(_finished_at)

        duration_ms = d.pop("duration_ms", UNSET)

        processed = d.pop("processed", UNSET)

        error = d.pop("error", UNSET)

        cycle_info = cls(
            started_at=started_at,
            finished_at=finished_at,
            duration_ms=duration_ms,
            processed=processed,
            error=error,
        )

        cycle_info.additional_properties = d
        return cycle_info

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
