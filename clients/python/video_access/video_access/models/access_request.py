from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.mode import Mode
from ..models.request_status import RequestStatus
from ..models.route import Route
from ..models.verdict import Verdict
from ..types import UNSET, Unset

T = TypeVar("T", bound="AccessRequest")


@_attrs_define
class AccessRequest:
    """Заявка на доступ к видео — без ПДн.

    Attributes:
        deal_id (int):
        form_id (str): Форма заявки из конфига (`ipeye_access`, `video_fragment`).
        status (RequestStatus): Состояние заявки в конечном автомате.
        mode (Mode): Теневой режим (изменения только в журнале) или боевой. `live` на машине с ролью `dev` — только для
            тестовых
            сделок (живая проверка), остальные сделки того же запуска обрабатываются в тени.
        reasons (list[str]): Коды причин REVIEW по алфавиту; пусто — причин нет.
        attempts (int): Попыток обработки после ошибок.
        created_at (datetime.datetime):
        updated_at (datetime.datetime):
        verdict (Verdict | Unset): Вердикт проверки документов и заявки.
        route (Route | Unset): Кто разбирает заявку: автоматически (PASS), жилец (письмо о документах), сотрудник.
        house_id (str | Unset): Дом из справочника (`h0001`); нет — дом не определён.
    """

    deal_id: int
    form_id: str
    status: RequestStatus
    mode: Mode
    reasons: list[str]
    attempts: int
    created_at: datetime.datetime
    updated_at: datetime.datetime
    verdict: Verdict | Unset = UNSET
    route: Route | Unset = UNSET
    house_id: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        deal_id = self.deal_id

        form_id = self.form_id

        status = self.status.value

        mode = self.mode.value

        reasons = self.reasons

        attempts = self.attempts

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        verdict: str | Unset = UNSET
        if not isinstance(self.verdict, Unset):
            verdict = self.verdict.value

        route: str | Unset = UNSET
        if not isinstance(self.route, Unset):
            route = self.route.value

        house_id = self.house_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "deal_id": deal_id,
                "form_id": form_id,
                "status": status,
                "mode": mode,
                "reasons": reasons,
                "attempts": attempts,
                "created_at": created_at,
                "updated_at": updated_at,
            }
        )
        if verdict is not UNSET:
            field_dict["verdict"] = verdict
        if route is not UNSET:
            field_dict["route"] = route
        if house_id is not UNSET:
            field_dict["house_id"] = house_id

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        deal_id = d.pop("deal_id")

        form_id = d.pop("form_id")

        status = RequestStatus(d.pop("status"))

        mode = Mode(d.pop("mode"))

        reasons = cast(list[str], d.pop("reasons"))

        attempts = d.pop("attempts")

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        updated_at = datetime.datetime.fromisoformat(d.pop("updated_at"))

        _verdict = d.pop("verdict", UNSET)
        verdict: Verdict | Unset
        if isinstance(_verdict, Unset):
            verdict = UNSET
        else:
            verdict = Verdict(_verdict)

        _route = d.pop("route", UNSET)
        route: Route | Unset
        if isinstance(_route, Unset):
            route = UNSET
        else:
            route = Route(_route)

        house_id = d.pop("house_id", UNSET)

        access_request = cls(
            deal_id=deal_id,
            form_id=form_id,
            status=status,
            mode=mode,
            reasons=reasons,
            attempts=attempts,
            created_at=created_at,
            updated_at=updated_at,
            verdict=verdict,
            route=route,
            house_id=house_id,
        )

        access_request.additional_properties = d
        return access_request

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
