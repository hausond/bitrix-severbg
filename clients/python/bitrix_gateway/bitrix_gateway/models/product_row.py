from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="ProductRow")


@_attrs_define
class ProductRow:
    """Товарная позиция сделки. Деньги — по стандарту §6.3: строка с десятичной точкой и двумя знаками после неё
    и код валюты ISO 4217; числа с плавающей точкой для денег не используются.

        Attributes:
            product_name (str):
            price (str): Цена за единицу (`PRICE` портала), округлённая до копеек, например `"1500.00"`. Example: 1500.00.
            currency (str): Валюта цены (ISO 4217) — валюта сделки (`currencyId`). Example: RUB.
            quantity (float):
    """

    product_name: str
    price: str
    currency: str
    quantity: float
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        product_name = self.product_name

        price = self.price

        currency = self.currency

        quantity = self.quantity

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "product_name": product_name,
                "price": price,
                "currency": currency,
                "quantity": quantity,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        product_name = d.pop("product_name")

        price = d.pop("price")

        currency = d.pop("currency")

        quantity = d.pop("quantity")

        product_row = cls(
            product_name=product_name,
            price=price,
            currency=currency,
            quantity=quantity,
        )

        product_row.additional_properties = d
        return product_row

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
