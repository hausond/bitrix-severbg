from http import HTTPStatus
from typing import Any
from urllib.parse import quote
from uuid import UUID

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.problem_details import ProblemDetails
from ...models.product_row_list import ProductRowList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    deal_id: int,
    *,
    x_request_id: UUID | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/deals/{deal_id}/product-rows".format(
            deal_id=quote(str(deal_id), safe=""),
        ),
    }

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ProblemDetails | ProductRowList | None:
    if response.status_code == 200:
        response_200 = ProductRowList.from_dict(response.json())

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
) -> Response[ProblemDetails | ProductRowList]:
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
    x_request_id: UUID | Unset = UNSET,
) -> Response[ProblemDetails | ProductRowList]:
    """Товарные позиции сделки

     `crm.deal.productrows.get`; валюта — из сделки (`crm.item.get`).

    Args:
        deal_id (int):
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ProblemDetails | ProductRowList]
    """

    kwargs = _get_kwargs(
        deal_id=deal_id,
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
    x_request_id: UUID | Unset = UNSET,
) -> ProblemDetails | ProductRowList | None:
    """Товарные позиции сделки

     `crm.deal.productrows.get`; валюта — из сделки (`crm.item.get`).

    Args:
        deal_id (int):
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ProblemDetails | ProductRowList
    """

    return sync_detailed(
        deal_id=deal_id,
        client=client,
        x_request_id=x_request_id,
    ).parsed


async def asyncio_detailed(
    deal_id: int,
    *,
    client: AuthenticatedClient | Client,
    x_request_id: UUID | Unset = UNSET,
) -> Response[ProblemDetails | ProductRowList]:
    """Товарные позиции сделки

     `crm.deal.productrows.get`; валюта — из сделки (`crm.item.get`).

    Args:
        deal_id (int):
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ProblemDetails | ProductRowList]
    """

    kwargs = _get_kwargs(
        deal_id=deal_id,
        x_request_id=x_request_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    deal_id: int,
    *,
    client: AuthenticatedClient | Client,
    x_request_id: UUID | Unset = UNSET,
) -> ProblemDetails | ProductRowList | None:
    """Товарные позиции сделки

     `crm.deal.productrows.get`; валюта — из сделки (`crm.item.get`).

    Args:
        deal_id (int):
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ProblemDetails | ProductRowList
    """

    return (
        await asyncio_detailed(
            deal_id=deal_id,
            client=client,
            x_request_id=x_request_id,
        )
    ).parsed
