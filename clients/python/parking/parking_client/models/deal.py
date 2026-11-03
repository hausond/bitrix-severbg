from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="Deal")


@_attrs_define
class Deal:
    """Прочитанная заявка воронки 1 (ФИО, телефон и номера — ПДн).

    Attributes:
        deal_id (int):
        ts (int): Когда прочитана (unix, с).
        stage_id (None | str | Unset):
        category_id (int | None | Unset):
        op (None | str | Unset): `add`, `remove`, `change`, `unknown`.
        plate (None | str | Unset):
        new_plate (None | str | Unset):
        place (None | str | Unset):
        park (None | str | Unset):
        camera_id (None | str | Unset):
        plates_n (int | None | Unset):
        removed_n (int | None | Unset):
        title (None | str | Unset):
        status (None | str | Unset): Итог обработки сервисом (`new`, `processing`, `done`, `error`, `review`).
        note (None | str | Unset):
        queued (int | None | Unset): 1 — стоит в очереди `C1:NEW`.
        moved_won (int | None | Unset): 1 — сервис уже перевёл заявку в `C1:WON` (защита от повторного письма жильцу).
        won_attempt (int | None | Unset): Номер попытки перевода в `C1:WON` для ключа идемпотентности шлюза.
        fio (None | str | Unset):
        phone (None | str | Unset):
    """

    deal_id: int
    ts: int
    stage_id: None | str | Unset = UNSET
    category_id: int | None | Unset = UNSET
    op: None | str | Unset = UNSET
    plate: None | str | Unset = UNSET
    new_plate: None | str | Unset = UNSET
    place: None | str | Unset = UNSET
    park: None | str | Unset = UNSET
    camera_id: None | str | Unset = UNSET
    plates_n: int | None | Unset = UNSET
    removed_n: int | None | Unset = UNSET
    title: None | str | Unset = UNSET
    status: None | str | Unset = UNSET
    note: None | str | Unset = UNSET
    queued: int | None | Unset = UNSET
    moved_won: int | None | Unset = UNSET
    won_attempt: int | None | Unset = UNSET
    fio: None | str | Unset = UNSET
    phone: None | str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        deal_id = self.deal_id

        ts = self.ts

        stage_id: None | str | Unset
        if isinstance(self.stage_id, Unset):
            stage_id = UNSET
        else:
            stage_id = self.stage_id

        category_id: int | None | Unset
        if isinstance(self.category_id, Unset):
            category_id = UNSET
        else:
            category_id = self.category_id

        op: None | str | Unset
        if isinstance(self.op, Unset):
            op = UNSET
        else:
            op = self.op

        plate: None | str | Unset
        if isinstance(self.plate, Unset):
            plate = UNSET
        else:
            plate = self.plate

        new_plate: None | str | Unset
        if isinstance(self.new_plate, Unset):
            new_plate = UNSET
        else:
            new_plate = self.new_plate

        place: None | str | Unset
        if isinstance(self.place, Unset):
            place = UNSET
        else:
            place = self.place

        park: None | str | Unset
        if isinstance(self.park, Unset):
            park = UNSET
        else:
            park = self.park

        camera_id: None | str | Unset
        if isinstance(self.camera_id, Unset):
            camera_id = UNSET
        else:
            camera_id = self.camera_id

        plates_n: int | None | Unset
        if isinstance(self.plates_n, Unset):
            plates_n = UNSET
        else:
            plates_n = self.plates_n

        removed_n: int | None | Unset
        if isinstance(self.removed_n, Unset):
            removed_n = UNSET
        else:
            removed_n = self.removed_n

        title: None | str | Unset
        if isinstance(self.title, Unset):
            title = UNSET
        else:
            title = self.title

        status: None | str | Unset
        if isinstance(self.status, Unset):
            status = UNSET
        else:
            status = self.status

        note: None | str | Unset
        if isinstance(self.note, Unset):
            note = UNSET
        else:
            note = self.note

        queued: int | None | Unset
        if isinstance(self.queued, Unset):
            queued = UNSET
        else:
            queued = self.queued

        moved_won: int | None | Unset
        if isinstance(self.moved_won, Unset):
            moved_won = UNSET
        else:
            moved_won = self.moved_won

        won_attempt: int | None | Unset
        if isinstance(self.won_attempt, Unset):
            won_attempt = UNSET
        else:
            won_attempt = self.won_attempt

        fio: None | str | Unset
        if isinstance(self.fio, Unset):
            fio = UNSET
        else:
            fio = self.fio

        phone: None | str | Unset
        if isinstance(self.phone, Unset):
            phone = UNSET
        else:
            phone = self.phone

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "deal_id": deal_id,
                "ts": ts,
            }
        )
        if stage_id is not UNSET:
            field_dict["stage_id"] = stage_id
        if category_id is not UNSET:
            field_dict["category_id"] = category_id
        if op is not UNSET:
            field_dict["op"] = op
        if plate is not UNSET:
            field_dict["plate"] = plate
        if new_plate is not UNSET:
            field_dict["new_plate"] = new_plate
        if place is not UNSET:
            field_dict["place"] = place
        if park is not UNSET:
            field_dict["park"] = park
        if camera_id is not UNSET:
            field_dict["camera_id"] = camera_id
        if plates_n is not UNSET:
            field_dict["plates_n"] = plates_n
        if removed_n is not UNSET:
            field_dict["removed_n"] = removed_n
        if title is not UNSET:
            field_dict["title"] = title
        if status is not UNSET:
            field_dict["status"] = status
        if note is not UNSET:
            field_dict["note"] = note
        if queued is not UNSET:
            field_dict["queued"] = queued
        if moved_won is not UNSET:
            field_dict["moved_won"] = moved_won
        if won_attempt is not UNSET:
            field_dict["won_attempt"] = won_attempt
        if fio is not UNSET:
            field_dict["fio"] = fio
        if phone is not UNSET:
            field_dict["phone"] = phone

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        deal_id = d.pop("deal_id")

        ts = d.pop("ts")

        def _parse_stage_id(data: object) -> None | str | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(None | str | Unset, data)

        stage_id = _parse_stage_id(d.pop("stage_id", UNSET))

        def _parse_category_id(data: object) -> int | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(int | None | Unset, data)

        category_id = _parse_category_id(d.pop("category_id", UNSET))

        def _parse_op(data: object) -> None | str | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(None | str | Unset, data)

        op = _parse_op(d.pop("op", UNSET))

        def _parse_plate(data: object) -> None | str | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(None | str | Unset, data)

        plate = _parse_plate(d.pop("plate", UNSET))

        def _parse_new_plate(data: object) -> None | str | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(None | str | Unset, data)

        new_plate = _parse_new_plate(d.pop("new_plate", UNSET))

        def _parse_place(data: object) -> None | str | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(None | str | Unset, data)

        place = _parse_place(d.pop("place", UNSET))

        def _parse_park(data: object) -> None | str | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(None | str | Unset, data)

        park = _parse_park(d.pop("park", UNSET))

        def _parse_camera_id(data: object) -> None | str | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(None | str | Unset, data)

        camera_id = _parse_camera_id(d.pop("camera_id", UNSET))

        def _parse_plates_n(data: object) -> int | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(int | None | Unset, data)

        plates_n = _parse_plates_n(d.pop("plates_n", UNSET))

        def _parse_removed_n(data: object) -> int | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(int | None | Unset, data)

        removed_n = _parse_removed_n(d.pop("removed_n", UNSET))

        def _parse_title(data: object) -> None | str | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(None | str | Unset, data)

        title = _parse_title(d.pop("title", UNSET))

        def _parse_status(data: object) -> None | str | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(None | str | Unset, data)

        status = _parse_status(d.pop("status", UNSET))

        def _parse_note(data: object) -> None | str | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(None | str | Unset, data)

        note = _parse_note(d.pop("note", UNSET))

        def _parse_queued(data: object) -> int | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(int | None | Unset, data)

        queued = _parse_queued(d.pop("queued", UNSET))

        def _parse_moved_won(data: object) -> int | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(int | None | Unset, data)

        moved_won = _parse_moved_won(d.pop("moved_won", UNSET))

        def _parse_won_attempt(data: object) -> int | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(int | None | Unset, data)

        won_attempt = _parse_won_attempt(d.pop("won_attempt", UNSET))

        def _parse_fio(data: object) -> None | str | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(None | str | Unset, data)

        fio = _parse_fio(d.pop("fio", UNSET))

        def _parse_phone(data: object) -> None | str | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(None | str | Unset, data)

        phone = _parse_phone(d.pop("phone", UNSET))

        deal = cls(
            deal_id=deal_id,
            ts=ts,
            stage_id=stage_id,
            category_id=category_id,
            op=op,
            plate=plate,
            new_plate=new_plate,
            place=place,
            park=park,
            camera_id=camera_id,
            plates_n=plates_n,
            removed_n=removed_n,
            title=title,
            status=status,
            note=note,
            queued=queued,
            moved_won=moved_won,
            won_attempt=won_attempt,
            fio=fio,
            phone=phone,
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
