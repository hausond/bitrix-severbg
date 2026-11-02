from http import HTTPStatus
from typing import Any
from uuid import UUID

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.access_request_list import AccessRequestList
from ...models.problem_details import ProblemDetails
from ...models.request_status import RequestStatus
from ...models.route import Route
from ...models.verdict import Verdict
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    status: list[RequestStatus] | Unset = UNSET,
    verdict: Verdict | Unset = UNSET,
    route: Route | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    params: dict[str, Any] = {}

    json_status: list[str] | Unset = UNSET
    if not isinstance(status, Unset):
        json_status = []
        for status_item_data in status:
            status_item = status_item_data.value
            json_status.append(status_item)

    params["status"] = json_status

    json_verdict: str | Unset = UNSET
    if not isinstance(verdict, Unset):
        json_verdict = verdict.value

    params["verdict"] = json_verdict

    json_route: str | Unset = UNSET
    if not isinstance(route, Unset):
        json_route = route.value

    params["route"] = json_route

    params["cursor"] = cursor

    params["limit"] = limit

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/requests",
        "params": params,
    }

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> AccessRequestList | ProblemDetails | None:
    if response.status_code == 200:
        response_200 = AccessRequestList.from_dict(response.json())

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
) -> Response[AccessRequestList | ProblemDetails]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    status: list[RequestStatus] | Unset = UNSET,
    verdict: Verdict | Unset = UNSET,
    route: Route | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> Response[AccessRequestList | ProblemDetails]:
    """Заявки

     Заявки по фильтру, новые (по `updated_at`) сначала.

    Args:
        status (list[RequestStatus] | Unset):
        verdict (Verdict | Unset): Вердикт проверки документов и заявки.
        route (Route | Unset): Кто разбирает заявку: автоматически (PASS), жилец (письмо о
            документах), сотрудник.
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[AccessRequestList | ProblemDetails]
    """

    kwargs = _get_kwargs(
        status=status,
        verdict=verdict,
        route=route,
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
    status: list[RequestStatus] | Unset = UNSET,
    verdict: Verdict | Unset = UNSET,
    route: Route | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> AccessRequestList | ProblemDetails | None:
    """Заявки

     Заявки по фильтру, новые (по `updated_at`) сначала.

    Args:
        status (list[RequestStatus] | Unset):
        verdict (Verdict | Unset): Вердикт проверки документов и заявки.
        route (Route | Unset): Кто разбирает заявку: автоматически (PASS), жилец (письмо о
            документах), сотрудник.
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        AccessRequestList | ProblemDetails
    """

    return sync_detailed(
        client=client,
        status=status,
        verdict=verdict,
        route=route,
        cursor=cursor,
        limit=limit,
        x_request_id=x_request_id,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    status: list[RequestStatus] | Unset = UNSET,
    verdict: Verdict | Unset = UNSET,
    route: Route | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> Response[AccessRequestList | ProblemDetails]:
    """Заявки

     Заявки по фильтру, новые (по `updated_at`) сначала.

    Args:
        status (list[RequestStatus] | Unset):
        verdict (Verdict | Unset): Вердикт проверки документов и заявки.
        route (Route | Unset): Кто разбирает заявку: автоматически (PASS), жилец (письмо о
            документах), сотрудник.
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[AccessRequestList | ProblemDetails]
    """

    kwargs = _get_kwargs(
        status=status,
        verdict=verdict,
        route=route,
        cursor=cursor,
        limit=limit,
        x_request_id=x_request_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    status: list[RequestStatus] | Unset = UNSET,
    verdict: Verdict | Unset = UNSET,
    route: Route | Unset = UNSET,
    cursor: str | Unset = UNSET,
    limit: int | Unset = 50,
    x_request_id: UUID | Unset = UNSET,
) -> AccessRequestList | ProblemDetails | None:
    """Заявки

     Заявки по фильтру, новые (по `updated_at`) сначала.

    Args:
        status (list[RequestStatus] | Unset):
        verdict (Verdict | Unset): Вердикт проверки документов и заявки.
        route (Route | Unset): Кто разбирает заявку: автоматически (PASS), жилец (письмо о
            документах), сотрудник.
        cursor (str | Unset):
        limit (int | Unset):  Default: 50.
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        AccessRequestList | ProblemDetails
    """

    return (
        await asyncio_detailed(
            client=client,
            status=status,
            verdict=verdict,
            route=route,
            cursor=cursor,
            limit=limit,
            x_request_id=x_request_id,
        )
    ).parsed
