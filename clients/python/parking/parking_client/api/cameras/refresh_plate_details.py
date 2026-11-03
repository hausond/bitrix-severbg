from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.plate_details_refresh import PlateDetailsRefresh
from ...models.problem_details import ProblemDetails
from ...types import UNSET, Response, Unset


def _get_kwargs(
    camera_id: str,
    *,
    x_request_id: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/cameras/{camera_id}/plate-details/refresh".format(
            camera_id=quote(str(camera_id), safe=""),
        ),
    }

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> PlateDetailsRefresh | ProblemDetails | None:
    if response.status_code == 200:
        response_200 = PlateDetailsRefresh.from_dict(response.json())

        return response_200

    if response.status_code == 401:
        response_401 = ProblemDetails.from_dict(response.json())

        return response_401

    if response.status_code == 404:
        response_404 = ProblemDetails.from_dict(response.json())

        return response_404

    if response.status_code == 502:
        response_502 = ProblemDetails.from_dict(response.json())

        return response_502

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[PlateDetailsRefresh | ProblemDetails]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    camera_id: str,
    *,
    client: AuthenticatedClient | Client,
    x_request_id: str | Unset = UNSET,
) -> Response[PlateDetailsRefresh | ProblemDetails]:
    """Перечитать номера и детали с камеры

     Только чтение камеры (`AddedPlates/GetId`, `AddedPlates/GetById`); результат — в кэш.

    Args:
        camera_id (str):
        x_request_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[PlateDetailsRefresh | ProblemDetails]
    """

    kwargs = _get_kwargs(
        camera_id=camera_id,
        x_request_id=x_request_id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    camera_id: str,
    *,
    client: AuthenticatedClient | Client,
    x_request_id: str | Unset = UNSET,
) -> PlateDetailsRefresh | ProblemDetails | None:
    """Перечитать номера и детали с камеры

     Только чтение камеры (`AddedPlates/GetId`, `AddedPlates/GetById`); результат — в кэш.

    Args:
        camera_id (str):
        x_request_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        PlateDetailsRefresh | ProblemDetails
    """

    return sync_detailed(
        camera_id=camera_id,
        client=client,
        x_request_id=x_request_id,
    ).parsed


async def asyncio_detailed(
    camera_id: str,
    *,
    client: AuthenticatedClient | Client,
    x_request_id: str | Unset = UNSET,
) -> Response[PlateDetailsRefresh | ProblemDetails]:
    """Перечитать номера и детали с камеры

     Только чтение камеры (`AddedPlates/GetId`, `AddedPlates/GetById`); результат — в кэш.

    Args:
        camera_id (str):
        x_request_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[PlateDetailsRefresh | ProblemDetails]
    """

    kwargs = _get_kwargs(
        camera_id=camera_id,
        x_request_id=x_request_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    camera_id: str,
    *,
    client: AuthenticatedClient | Client,
    x_request_id: str | Unset = UNSET,
) -> PlateDetailsRefresh | ProblemDetails | None:
    """Перечитать номера и детали с камеры

     Только чтение камеры (`AddedPlates/GetId`, `AddedPlates/GetById`); результат — в кэш.

    Args:
        camera_id (str):
        x_request_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        PlateDetailsRefresh | ProblemDetails
    """

    return (
        await asyncio_detailed(
            camera_id=camera_id,
            client=client,
            x_request_id=x_request_id,
        )
    ).parsed
