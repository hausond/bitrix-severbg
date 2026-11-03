from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="SalesRow")


@_attrs_define
class SalesRow:
    """
    Attributes:
        deal_id (int):
        category (int):
        stage (str):
        month (str):
        service (str):
        qty (float):
        price (float):
        amount (float):
    """

    deal_id: int
    category: int
    stage: str
    month: str
    service: str
    qty: float
    price: float
    amount: float
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        deal_id = self.deal_id

        category = self.category

        stage = self.stage

        month = self.month

        service = self.service

        qty = self.qty

        price = self.price

        amount = self.amount

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "deal_id": deal_id,
                "category": category,
                "stage": stage,
                "month": month,
                "service": service,
                "qty": qty,
                "price": price,
                "amount": amount,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        deal_id = d.pop("deal_id")

        category = d.pop("category")

        stage = d.pop("stage")

        month = d.pop("month")

        service = d.pop("service")

        qty = d.pop("qty")

        price = d.pop("price")

        amount = d.pop("amount")

        sales_row = cls(
            deal_id=deal_id,
            category=category,
            stage=stage,
            month=month,
            service=service,
            qty=qty,
            price=price,
            amount=amount,
        )

        sales_row.additional_properties = d
        return sales_row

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
