from http import HTTPStatus
from typing import Any
from urllib.parse import quote
from uuid import UUID

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.activity_direction import ActivityDirection
from ...models.activity_list import ActivityList
from ...models.list_deal_activities_type import ListDealActivitiesType
from ...models.problem_details import ProblemDetails
from ...types import UNSET, Response, Unset


def _get_kwargs(
    deal_id: int,
    *,
    type_: ListDealActivitiesType | Unset = UNSET,
    direction: ActivityDirection | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    params: dict[str, Any] = {}

    json_type_: str | Unset = UNSET
    if not isinstance(type_, Unset):
        json_type_ = type_.value

    params["type"] = json_type_

    json_direction: str | Unset = UNSET
    if not isinstance(direction, Unset):
        json_direction = direction.value

    params["direction"] = json_direction

    params["cursor"] = cursor

    params["limit"] = limit

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/deals/{deal_id}/activities".format(
            deal_id=quote(str(deal_id), safe=""),
        ),
        "params": params,
    }

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ActivityList | ProblemDetails | None:
    if response.status_code == 200:
        response_200 = ActivityList.from_dict(response.json())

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

    if response.status_code == 404:
        response_404 = ProblemDetails.from_dict(response.json())

        return response_404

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
) -> Response[ActivityList | ProblemDetails]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    deal_id: int,
    *,
    client: AuthenticatedClient | Client,
    type_: ListDealActivitiesType | Unset = UNSET,
    direction: ActivityDirection | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> Response[ActivityList | ProblemDetails]:
    """Дела сделки

     `crm.activity.list` (`OWNER_TYPE_ID=2`, `OWNER_ID=deal_id`). Тема и текст писем — ПДн жильцов
    (в письме о доступе — пароль): не выводить без обезличивания.

    Args:
        deal_id (int):
        type_ (ListDealActivitiesType | Unset):
        direction (ActivityDirection | Unset): Направление (`DIRECTION`: 1 — входящее, 2 —
            исходящее).
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ActivityList | ProblemDetails]
    """

    kwargs = _get_kwargs(
        deal_id=deal_id,
        type_=type_,
        direction=direction,
        cursor=cursor,
        limit=limit,
        x_request_id=x_request_id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    deal_id: int,
    *,
    client: AuthenticatedClient | Client,
    type_: ListDealActivitiesType | Unset = UNSET,
    direction: ActivityDirection | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> ActivityList | ProblemDetails | None:
    """Дела сделки

     `crm.activity.list` (`OWNER_TYPE_ID=2`, `OWNER_ID=deal_id`). Тема и текст писем — ПДн жильцов
    (в письме о доступе — пароль): не выводить без обезличивания.

    Args:
        deal_id (int):
        type_ (ListDealActivitiesType | Unset):
        direction (ActivityDirection | Unset): Направление (`DIRECTION`: 1 — входящее, 2 —
            исходящее).
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ActivityList | ProblemDetails
    """

    return sync_detailed(
        deal_id=deal_id,
        client=client,
        type_=type_,
        direction=direction,
        cursor=cursor,
        limit=limit,
        x_request_id=x_request_id,
    ).parsed


async def asyncio_detailed(
    deal_id: int,
    *,
    client: AuthenticatedClient | Client,
    type_: ListDealActivitiesType | Unset = UNSET,
    direction: ActivityDirection | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> Response[ActivityList | ProblemDetails]:
    """Дела сделки

     `crm.activity.list` (`OWNER_TYPE_ID=2`, `OWNER_ID=deal_id`). Тема и текст писем — ПДн жильцов
    (в письме о доступе — пароль): не выводить без обезличивания.

    Args:
        deal_id (int):
        type_ (ListDealActivitiesType | Unset):
        direction (ActivityDirection | Unset): Направление (`DIRECTION`: 1 — входящее, 2 —
            исходящее).
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ActivityList | ProblemDetails]
    """

    kwargs = _get_kwargs(
        deal_id=deal_id,
        type_=type_,
        direction=direction,
        cursor=cursor,
        limit=limit,
        x_request_id=x_request_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    deal_id: int,
    *,
    client: AuthenticatedClient | Client,
    type_: ListDealActivitiesType | Unset = UNSET,
    direction: ActivityDirection | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> ActivityList | ProblemDetails | None:
    """Дела сделки

     `crm.activity.list` (`OWNER_TYPE_ID=2`, `OWNER_ID=deal_id`). Тема и текст писем — ПДн жильцов
    (в письме о доступе — пароль): не выводить без обезличивания.

    Args:
        deal_id (int):
        type_ (ListDealActivitiesType | Unset):
        direction (ActivityDirection | Unset): Направление (`DIRECTION`: 1 — входящее, 2 —
            исходящее).
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ActivityList | ProblemDetails
    """

    return (
        await asyncio_detailed(
            deal_id=deal_id,
            client=client,
            type_=type_,
            direction=direction,
            cursor=cursor,
            limit=limit,
            x_request_id=x_request_id,
        )
    ).parsed
