import datetime
from http import HTTPStatus
from typing import Any
from uuid import UUID

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.problem_details import ProblemDetails
from ...models.stage_move_list import StageMoveList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    category_id: int,
    stage_id: str,
    since: datetime.datetime | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    params: dict[str, Any] = {}

    params["category_id"] = category_id

    params["stage_id"] = stage_id

    json_since: str | Unset = UNSET
    if not isinstance(since, Unset):
        json_since = since.isoformat()
    params["since"] = json_since

    params["cursor"] = cursor

    params["limit"] = limit

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/stage-history",
        "params": params,
    }

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ProblemDetails | StageMoveList | None:
    if response.status_code == 200:
        response_200 = StageMoveList.from_dict(response.json())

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
) -> Response[ProblemDetails | StageMoveList]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    category_id: int,
    stage_id: str,
    since: datetime.datetime | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> Response[ProblemDetails | StageMoveList]:
    """Переходы сделок на стадию

     `crm.stagehistory.list` (`entityTypeId=2`), новые сначала.

    Args:
        category_id (int):
        stage_id (str): Стадия сделки (`STATUS_ID` справочника стадий), например `C5:NEW`.
        since (datetime.datetime | Unset):
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ProblemDetails | StageMoveList]
    """

    kwargs = _get_kwargs(
        category_id=category_id,
        stage_id=stage_id,
        since=since,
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
    category_id: int,
    stage_id: str,
    since: datetime.datetime | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> ProblemDetails | StageMoveList | None:
    """Переходы сделок на стадию

     `crm.stagehistory.list` (`entityTypeId=2`), новые сначала.

    Args:
        category_id (int):
        stage_id (str): Стадия сделки (`STATUS_ID` справочника стадий), например `C5:NEW`.
        since (datetime.datetime | Unset):
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ProblemDetails | StageMoveList
    """

    return sync_detailed(
        client=client,
        category_id=category_id,
        stage_id=stage_id,
        since=since,
        cursor=cursor,
        limit=limit,
        x_request_id=x_request_id,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    category_id: int,
    stage_id: str,
    since: datetime.datetime | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> Response[ProblemDetails | StageMoveList]:
    """Переходы сделок на стадию

     `crm.stagehistory.list` (`entityTypeId=2`), новые сначала.

    Args:
        category_id (int):
        stage_id (str): Стадия сделки (`STATUS_ID` справочника стадий), например `C5:NEW`.
        since (datetime.datetime | Unset):
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ProblemDetails | StageMoveList]
    """

    kwargs = _get_kwargs(
        category_id=category_id,
        stage_id=stage_id,
        since=since,
        cursor=cursor,
        limit=limit,
        x_request_id=x_request_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    category_id: int,
    stage_id: str,
    since: datetime.datetime | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> ProblemDetails | StageMoveList | None:
    """Переходы сделок на стадию

     `crm.stagehistory.list` (`entityTypeId=2`), новые сначала.

    Args:
        category_id (int):
        stage_id (str): Стадия сделки (`STATUS_ID` справочника стадий), например `C5:NEW`.
        since (datetime.datetime | Unset):
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ProblemDetails | StageMoveList
    """

    return (
        await asyncio_detailed(
            client=client,
            category_id=category_id,
            stage_id=stage_id,
            since=since,
            cursor=cursor,
            limit=limit,
            x_request_id=x_request_id,
        )
    ).parsed
