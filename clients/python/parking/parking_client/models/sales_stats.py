from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.sales_category_total import SalesCategoryTotal
    from ..models.sales_row import SalesRow
    from ..models.sales_service import SalesService
    from ..models.sales_stats_by_month import SalesStatsByMonth
    from ..models.sales_totals import SalesTotals


T = TypeVar("T", bound="SalesStats")


@_attrs_define
class SalesStats:
    """
    Attributes:
        ok (bool):
        services (list[SalesService]):
        months (list[str]):
        by_month (SalesStatsByMonth): `ГГГГ-ММ` → услуга → выручка, руб.
        rows (list[SalesRow]):
        totals (SalesTotals):
        categories (list[int]):
        by_category (list[SalesCategoryTotal]):
        deals_scanned (int):
        errors (list[str]): Воронки, которые не удалось прочитать (например, `403` политики шлюза), — сбор не
            прерывается.
        generated (str): Когда собрано (`ДД.ММ.ГГГГ ЧЧ:ММ`, местное).
        from_cache (bool):
        cached_at (float | Unset): Когда собрано (unix, с).
    """

    ok: bool
    services: list[SalesService]
    months: list[str]
    by_month: SalesStatsByMonth
    rows: list[SalesRow]
    totals: SalesTotals
    categories: list[int]
    by_category: list[SalesCategoryTotal]
    deals_scanned: int
    errors: list[str]
    generated: str
    from_cache: bool
    cached_at: float | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        ok = self.ok

        services = []
        for services_item_data in self.services:
            services_item = services_item_data.to_dict()
            services.append(services_item)

        months = self.months

        by_month = self.by_month.to_dict()

        rows = []
        for rows_item_data in self.rows:
            rows_item = rows_item_data.to_dict()
            rows.append(rows_item)

        totals = self.totals.to_dict()

        categories = self.categories

        by_category = []
        for by_category_item_data in self.by_category:
            by_category_item = by_category_item_data.to_dict()
            by_category.append(by_category_item)

        deals_scanned = self.deals_scanned

        errors = self.errors

        generated = self.generated

        from_cache = self.from_cache

        cached_at = self.cached_at

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "ok": ok,
                "services": services,
                "months": months,
                "by_month": by_month,
                "rows": rows,
                "totals": totals,
                "categories": categories,
                "by_category": by_category,
                "deals_scanned": deals_scanned,
                "errors": errors,
                "generated": generated,
                "from_cache": from_cache,
            }
        )
        if cached_at is not UNSET:
            field_dict["cached_at"] = cached_at

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sales_category_total import SalesCategoryTotal  # noqa: PLC0415
        from ..models.sales_row import SalesRow  # noqa: PLC0415
        from ..models.sales_service import SalesService  # noqa: PLC0415
        from ..models.sales_stats_by_month import SalesStatsByMonth  # noqa: PLC0415
        from ..models.sales_totals import SalesTotals  # noqa: PLC0415

        d = dict(src_dict)
        ok = d.pop("ok")

        services = []
        _services = d.pop("services")
        for services_item_data in _services:
            services_item = SalesService.from_dict(services_item_data)

            services.append(services_item)

        months = cast(list[str], d.pop("months"))

        by_month = SalesStatsByMonth.from_dict(d.pop("by_month"))

        rows = []
        _rows = d.pop("rows")
        for rows_item_data in _rows:
            rows_item = SalesRow.from_dict(rows_item_data)

            rows.append(rows_item)

        totals = SalesTotals.from_dict(d.pop("totals"))

        categories = cast(list[int], d.pop("categories"))

        by_category = []
        _by_category = d.pop("by_category")
        for by_category_item_data in _by_category:
            by_category_item = SalesCategoryTotal.from_dict(by_category_item_data)

            by_category.append(by_category_item)

        deals_scanned = d.pop("deals_scanned")

        errors = cast(list[str], d.pop("errors"))

        generated = d.pop("generated")

        from_cache = d.pop("from_cache")

        cached_at = d.pop("cached_at", UNSET)

        sales_stats = cls(
            ok=ok,
            services=services,
            months=months,
            by_month=by_month,
            rows=rows,
            totals=totals,
            categories=categories,
            by_category=by_category,
            deals_scanned=deals_scanned,
            errors=errors,
            generated=generated,
            from_cache=from_cache,
            cached_at=cached_at,
        )

        sales_stats.additional_properties = d
        return sales_stats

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
