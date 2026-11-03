from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="AutosyncState")


@_attrs_define
class AutosyncState:
    """
    Attributes:
        running (bool):
        dry_run (bool): true — теневой режим (ничего не меняется).
        interval (int): Пауза между циклами, с.
        halt_reason (str): Причина последней аварийной остановки; нет — пустая строка.
        halt_time (str):
    """

    running: bool
    dry_run: bool
    interval: int
    halt_reason: str
    halt_time: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        running = self.running

        dry_run = self.dry_run

        interval = self.interval

        halt_reason = self.halt_reason

        halt_time = self.halt_time

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "running": running,
                "dry_run": dry_run,
                "interval": interval,
                "halt_reason": halt_reason,
                "halt_time": halt_time,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        running = d.pop("running")

        dry_run = d.pop("dry_run")

        interval = d.pop("interval")

        halt_reason = d.pop("halt_reason")

        halt_time = d.pop("halt_time")

        autosync_state = cls(
            running=running,
            dry_run=dry_run,
            interval=interval,
            halt_reason=halt_reason,
            halt_time=halt_time,
        )

        autosync_state.additional_properties = d
        return autosync_state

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
