from http import HTTPStatus
from typing import Any
from uuid import UUID

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.journal_entry_list import JournalEntryList
from ...models.problem_details import ProblemDetails
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    deal_id: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    params: dict[str, Any] = {}

    params["deal_id"] = deal_id

    params["cursor"] = cursor

    params["limit"] = limit

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/journal",
        "params": params,
    }

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> JournalEntryList | ProblemDetails | None:
    if response.status_code == 200:
        response_200 = JournalEntryList.from_dict(response.json())

        return response_200

    if response.status_code == 400:
        response_400 = ProblemDetails.from_dict(response.json())

        return response_400

    if response.status_code == 401:
        response_401 = ProblemDetails.from_dict(response.json())

        return response_401

    if response.status_code == 500:
        response_500 = ProblemDetails.from_dict(response.json())

        return response_500

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[JournalEntryList | ProblemDetails]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    deal_id: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> Response[JournalEntryList | ProblemDetails]:
    """Журнал действий

     Записи журнала действий автомата, новые (по `started_at`) сначала.

    Args:
        deal_id (int | Unset):
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[JournalEntryList | ProblemDetails]
    """

    kwargs = _get_kwargs(
        deal_id=deal_id,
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
    deal_id: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> JournalEntryList | ProblemDetails | None:
    """Журнал действий

     Записи журнала действий автомата, новые (по `started_at`) сначала.

    Args:
        deal_id (int | Unset):
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        JournalEntryList | ProblemDetails
    """

    return sync_detailed(
        client=client,
        deal_id=deal_id,
        cursor=cursor,
        limit=limit,
        x_request_id=x_request_id,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    deal_id: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> Response[JournalEntryList | ProblemDetails]:
    """Журнал действий

     Записи журнала действий автомата, новые (по `started_at`) сначала.

    Args:
        deal_id (int | Unset):
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[JournalEntryList | ProblemDetails]
    """

    kwargs = _get_kwargs(
        deal_id=deal_id,
        cursor=cursor,
        limit=limit,
        x_request_id=x_request_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    deal_id: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> JournalEntryList | ProblemDetails | None:
    """Журнал действий

     Записи журнала действий автомата, новые (по `started_at`) сначала.

    Args:
        deal_id (int | Unset):
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        JournalEntryList | ProblemDetails
    """

    return (
        await asyncio_detailed(
            client=client,
            deal_id=deal_id,
            cursor=cursor,
            limit=limit,
            x_request_id=x_request_id,
        )
    ).parsed
