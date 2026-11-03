from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.problem_details import ProblemDetails
from ...models.sales_stats import SalesStats
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    months: int | Unset = 0,
    refresh: bool | Unset = False,
    x_request_id: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    params: dict[str, Any] = {}

    params["months"] = months

    params["refresh"] = refresh

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/sales/stats",
        "params": params,
    }

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ProblemDetails | SalesStats | None:
    if response.status_code == 200:
        response_200 = SalesStats.from_dict(response.json())

        return response_200

    if response.status_code == 400:
        response_400 = ProblemDetails.from_dict(response.json())

        return response_400

    if response.status_code == 401:
        response_401 = ProblemDetails.from_dict(response.json())

        return response_401

    if response.status_code == 502:
        response_502 = ProblemDetails.from_dict(response.json())

        return response_502

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[ProblemDetails | SalesStats]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    months: int | Unset = 0,
    refresh: bool | Unset = False,
    x_request_id: str | Unset = UNSET,
) -> Response[ProblemDetails | SalesStats]:
    """Статистика продаж по услугам

     Товарные позиции сделок на успешных стадиях всех воронок (`listDeals`, `listDealProductRows`); кэш
    30 мин.
    Сбор долгий: при лимите портала 1 запрос/с — минуты.

    Args:
        months (int | Unset):  Default: 0.
        refresh (bool | Unset):  Default: False.
        x_request_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ProblemDetails | SalesStats]
    """

    kwargs = _get_kwargs(
        months=months,
        refresh=refresh,
        x_request_id=x_request_id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    months: int | Unset = 0,
    refresh: bool | Unset = False,
    x_request_id: str | Unset = UNSET,
) -> ProblemDetails | SalesStats | None:
    """Статистика продаж по услугам

     Товарные позиции сделок на успешных стадиях всех воронок (`listDeals`, `listDealProductRows`); кэш
    30 мин.
    Сбор долгий: при лимите портала 1 запрос/с — минуты.

    Args:
        months (int | Unset):  Default: 0.
        refresh (bool | Unset):  Default: False.
        x_request_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ProblemDetails | SalesStats
    """

    return sync_detailed(
        client=client,
        months=months,
        refresh=refresh,
        x_request_id=x_request_id,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    months: int | Unset = 0,
    refresh: bool | Unset = False,
    x_request_id: str | Unset = UNSET,
) -> Response[ProblemDetails | SalesStats]:
    """Статистика продаж по услугам

     Товарные позиции сделок на успешных стадиях всех воронок (`listDeals`, `listDealProductRows`); кэш
    30 мин.
    Сбор долгий: при лимите портала 1 запрос/с — минуты.

    Args:
        months (int | Unset):  Default: 0.
        refresh (bool | Unset):  Default: False.
        x_request_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ProblemDetails | SalesStats]
    """

    kwargs = _get_kwargs(
        months=months,
        refresh=refresh,
        x_request_id=x_request_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    months: int | Unset = 0,
    refresh: bool | Unset = False,
    x_request_id: str | Unset = UNSET,
) -> ProblemDetails | SalesStats | None:
    """Статистика продаж по услугам

     Товарные позиции сделок на успешных стадиях всех воронок (`listDeals`, `listDealProductRows`); кэш
    30 мин.
    Сбор долгий: при лимите портала 1 запрос/с — минуты.

    Args:
        months (int | Unset):  Default: 0.
        refresh (bool | Unset):  Default: False.
        x_request_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ProblemDetails | SalesStats
    """

    return (
        await asyncio_detailed(
            client=client,
            months=months,
            refresh=refresh,
            x_request_id=x_request_id,
        )
    ).parsed
