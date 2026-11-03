from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.diagnostics_check_level import DiagnosticsCheckLevel

T = TypeVar("T", bound="DiagnosticsCheck")


@_attrs_define
class DiagnosticsCheck:
    """
    Attributes:
        check (str):
        ok (bool):
        level (DiagnosticsCheckLevel):
        detail (str):
    """

    check: str
    ok: bool
    level: DiagnosticsCheckLevel
    detail: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        check = self.check

        ok = self.ok

        level = self.level.value

        detail = self.detail

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "check": check,
                "ok": ok,
                "level": level,
                "detail": detail,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        check = d.pop("check")

        ok = d.pop("ok")

        level = DiagnosticsCheckLevel(d.pop("level"))

        detail = d.pop("detail")

        diagnostics_check = cls(
            check=check,
            ok=ok,
            level=level,
            detail=detail,
        )

        diagnostics_check.additional_properties = d
        return diagnostics_check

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
