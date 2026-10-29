from http import HTTPStatus
from typing import Any
from uuid import UUID

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.deal_list import DealList
from ...models.list_deals_order import ListDealsOrder
from ...models.problem_details import ProblemDetails
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    category_id: int | Unset = UNSET,
    stage_id: list[str] | Unset = UNSET,
    id: list[int] | Unset = UNSET,
    select: list[str] | Unset = UNSET,
    order: ListDealsOrder | Unset = ListDealsOrder.ID_DESC,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    params: dict[str, Any] = {}

    params["category_id"] = category_id

    json_stage_id: list[str] | Unset = UNSET
    if not isinstance(stage_id, Unset):
        json_stage_id = stage_id

    params["stage_id"] = json_stage_id

    json_id: list[int] | Unset = UNSET
    if not isinstance(id, Unset):
        json_id = id

    params["id"] = json_id

    json_select: list[str] | Unset = UNSET
    if not isinstance(select, Unset):
        json_select = select

    params["select"] = json_select

    json_order: str | Unset = UNSET
    if not isinstance(order, Unset):
        json_order = order.value

    params["order"] = json_order

    params["cursor"] = cursor

    params["limit"] = limit

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/deals",
        "params": params,
    }

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> DealList | ProblemDetails | None:
    if response.status_code == 200:
        response_200 = DealList.from_dict(response.json())

        return response_200

    if response.status_code == 400:
        response_400 = ProblemDetails.from_dict(response.json())

        return response_400

    if response.status_code == 401:
        response_401 = ProblemDetails.from_dict(response.json())

        return response_401

    if response.status_code == 403:
        response_403 = ProblemDetails.from_dict(response.json())

        return response_403

    if response.status_code == 429:
        response_429 = ProblemDetails.from_dict(response.json())

        return response_429

    if response.status_code == 500:
        response_500 = ProblemDetails.from_dict(response.json())

        return response_500

    if response.status_code == 502:
        response_502 = ProblemDetails.from_dict(response.json())

        return response_502

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[DealList | ProblemDetails]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    category_id: int | Unset = UNSET,
    stage_id: list[str] | Unset = UNSET,
    id: list[int] | Unset = UNSET,
    select: list[str] | Unset = UNSET,
    order: ListDealsOrder | Unset = ListDealsOrder.ID_DESC,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> Response[DealList | ProblemDetails]:
    """Сделки по фильтру

     `crm.item.list` (`entityTypeId=2`, `useOriginalUfNames=Y`). Все условия выполняются на стороне
    портала,
    страницы портала шлюз обходит сам; `cursor` — непрозрачная строка из `next_cursor`.

    Портал с `useOriginalUfNames=Y` и явным `select` отдаёт строки пустыми массивами, поэтому шлюз
    всегда
    запрашивает все поля и отрезает лишние у себя: `select` ограничивает только состав `fields` в
    ответе.
    Воронки — только разрешённые политикой вызывающего (иначе `403 forbidden_by_guard`).

    Args:
        category_id (int | Unset):
        stage_id (list[str] | Unset):
        id (list[int] | Unset):
        select (list[str] | Unset):
        order (ListDealsOrder | Unset):  Default: ListDealsOrder.ID_DESC.
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[DealList | ProblemDetails]
    """

    kwargs = _get_kwargs(
        category_id=category_id,
        stage_id=stage_id,
        id=id,
        select=select,
        order=order,
        cursor=cursor,
        limit=limit,
        x_request_id=x_request_id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    category_id: int | Unset = UNSET,
    stage_id: list[str] | Unset = UNSET,
    id: list[int] | Unset = UNSET,
    select: list[str] | Unset = UNSET,
    order: ListDealsOrder | Unset = ListDealsOrder.ID_DESC,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> DealList | ProblemDetails | None:
    """Сделки по фильтру

     `crm.item.list` (`entityTypeId=2`, `useOriginalUfNames=Y`). Все условия выполняются на стороне
    портала,
    страницы портала шлюз обходит сам; `cursor` — непрозрачная строка из `next_cursor`.

    Портал с `useOriginalUfNames=Y` и явным `select` отдаёт строки пустыми массивами, поэтому шлюз
    всегда
    запрашивает все поля и отрезает лишние у себя: `select` ограничивает только состав `fields` в
    ответе.
    Воронки — только разрешённые политикой вызывающего (иначе `403 forbidden_by_guard`).

    Args:
        category_id (int | Unset):
        stage_id (list[str] | Unset):
        id (list[int] | Unset):
        select (list[str] | Unset):
        order (ListDealsOrder | Unset):  Default: ListDealsOrder.ID_DESC.
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        DealList | ProblemDetails
    """

    return sync_detailed(
        client=client,
        category_id=category_id,
        stage_id=stage_id,
        id=id,
        select=select,
        order=order,
        cursor=cursor,
        limit=limit,
        x_request_id=x_request_id,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    category_id: int | Unset = UNSET,
    stage_id: list[str] | Unset = UNSET,
    id: list[int] | Unset = UNSET,
    select: list[str] | Unset = UNSET,
    order: ListDealsOrder | Unset = ListDealsOrder.ID_DESC,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> Response[DealList | ProblemDetails]:
    """Сделки по фильтру

     `crm.item.list` (`entityTypeId=2`, `useOriginalUfNames=Y`). Все условия выполняются на стороне
    портала,
    страницы портала шлюз обходит сам; `cursor` — непрозрачная строка из `next_cursor`.

    Портал с `useOriginalUfNames=Y` и явным `select` отдаёт строки пустыми массивами, поэтому шлюз
    всегда
    запрашивает все поля и отрезает лишние у себя: `select` ограничивает только состав `fields` в
    ответе.
    Воронки — только разрешённые политикой вызывающего (иначе `403 forbidden_by_guard`).

    Args:
        category_id (int | Unset):
        stage_id (list[str] | Unset):
        id (list[int] | Unset):
        select (list[str] | Unset):
        order (ListDealsOrder | Unset):  Default: ListDealsOrder.ID_DESC.
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[DealList | ProblemDetails]
    """

    kwargs = _get_kwargs(
        category_id=category_id,
        stage_id=stage_id,
        id=id,
        select=select,
        order=order,
        cursor=cursor,
        limit=limit,
        x_request_id=x_request_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    category_id: int | Unset = UNSET,
    stage_id: list[str] | Unset = UNSET,
    id: list[int] | Unset = UNSET,
    select: list[str] | Unset = UNSET,
    order: ListDealsOrder | Unset = ListDealsOrder.ID_DESC,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> DealList | ProblemDetails | None:
    """Сделки по фильтру

     `crm.item.list` (`entityTypeId=2`, `useOriginalUfNames=Y`). Все условия выполняются на стороне
    портала,
    страницы портала шлюз обходит сам; `cursor` — непрозрачная строка из `next_cursor`.

    Портал с `useOriginalUfNames=Y` и явным `select` отдаёт строки пустыми массивами, поэтому шлюз
    всегда
    запрашивает все поля и отрезает лишние у себя: `select` ограничивает только состав `fields` в
    ответе.
    Воронки — только разрешённые политикой вызывающего (иначе `403 forbidden_by_guard`).

    Args:
        category_id (int | Unset):
        stage_id (list[str] | Unset):
        id (list[int] | Unset):
        select (list[str] | Unset):
        order (ListDealsOrder | Unset):  Default: ListDealsOrder.ID_DESC.
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        DealList | ProblemDetails
    """

    return (
        await asyncio_detailed(
            client=client,
            category_id=category_id,
            stage_id=stage_id,
            id=id,
            select=select,
            order=order,
            cursor=cursor,
            limit=limit,
            x_request_id=x_request_id,
        )
    ).parsed
