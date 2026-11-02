from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.journal_entry_state import JournalEntryState
from ..models.mode import Mode
from ..types import UNSET, Unset

T = TypeVar("T", bound="JournalEntry")


@_attrs_define
class JournalEntry:
    """Запись журнала действий автомата: пишется до внешнего действия (`started`) и после (`done`).
    `started` без `done` — исход неизвестен, действие не повторяется вслепую.

        Attributes:
            deal_id (int):
            step (str): Шаг автомата (`emailing`, `moving_stage`, `reminder:2`, …).
            state (JournalEntryState):
            mode (Mode): Теневой режим (изменения только в журнале) или боевой. `live` на машине с ролью `dev` — только для
                тестовых
                сделок (живая проверка), остальные сделки того же запуска обрабатываются в тени.
            started_at (datetime.datetime):
            result (str | Unset): Результат шага без ПДн (например, id созданного дела); нет — пусто.
            done_at (datetime.datetime | Unset): Нет — действие не подтверждено.
    """

    deal_id: int
    step: str
    state: JournalEntryState
    mode: Mode
    started_at: datetime.datetime
    result: str | Unset = UNSET
    done_at: datetime.datetime | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        deal_id = self.deal_id

        step = self.step

        state = self.state.value

        mode = self.mode.value

        started_at = self.started_at.isoformat()

        result = self.result

        done_at: str | Unset = UNSET
        if not isinstance(self.done_at, Unset):
            done_at = self.done_at.isoformat()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "deal_id": deal_id,
                "step": step,
                "state": state,
                "mode": mode,
                "started_at": started_at,
            }
        )
        if result is not UNSET:
            field_dict["result"] = result
        if done_at is not UNSET:
            field_dict["done_at"] = done_at

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        deal_id = d.pop("deal_id")

        step = d.pop("step")

        state = JournalEntryState(d.pop("state"))

        mode = Mode(d.pop("mode"))

        started_at = datetime.datetime.fromisoformat(d.pop("started_at"))

        result = d.pop("result", UNSET)

        _done_at = d.pop("done_at", UNSET)
        done_at: datetime.datetime | Unset
        if isinstance(_done_at, Unset):
            done_at = UNSET
        else:
            done_at = datetime.datetime.fromisoformat(_done_at)

        journal_entry = cls(
            deal_id=deal_id,
            step=step,
            state=state,
            mode=mode,
            started_at=started_at,
            result=result,
            done_at=done_at,
        )

        journal_entry.additional_properties = d
        return journal_entry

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
