from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.plate_details_request import PlateDetailsRequest
from ...models.plate_details_response import PlateDetailsResponse
from ...models.problem_details import ProblemDetails
from ...types import Response


def _get_kwargs(
    camera_id: str,
    *,
    body: PlateDetailsRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/cameras/{camera_id}/plates/details".format(
            camera_id=quote(str(camera_id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> PlateDetailsResponse | ProblemDetails | None:
    if response.status_code == 200:
        response_200 = PlateDetailsResponse.from_dict(response.json())

        return response_200

    if response.status_code == 400:
        response_400 = ProblemDetails.from_dict(response.json())

        return response_400

    if response.status_code == 401:
        response_401 = ProblemDetails.from_dict(response.json())

        return response_401

    if response.status_code == 404:
        response_404 = ProblemDetails.from_dict(response.json())

        return response_404

    if response.status_code == 500:
        response_500 = ProblemDetails.from_dict(response.json())

        return response_500

    if response.status_code == 502:
        response_502 = ProblemDetails.from_dict(response.json())

        return response_502

    if response.status_code == 503:
        response_503 = ProblemDetails.from_dict(response.json())

        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[PlateDetailsResponse | ProblemDetails]:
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
    body: PlateDetailsRequest,
) -> Response[PlateDetailsResponse | ProblemDetails]:
    """Детали номеров по их идентификаторам

     Выполняет запрос AddedPlates/GetById к камере для пачки номеров.
    Возвращает поля PlateInfo (номер, цвет, владелец, телефон, марка, тип, примечание).

    Args:
        camera_id (str):
        body (PlateDetailsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[PlateDetailsResponse | ProblemDetails]
    """

    kwargs = _get_kwargs(
        camera_id=camera_id,
        body=body,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    camera_id: str,
    *,
    client: AuthenticatedClient | Client,
    body: PlateDetailsRequest,
) -> PlateDetailsResponse | ProblemDetails | None:
    """Детали номеров по их идентификаторам

     Выполняет запрос AddedPlates/GetById к камере для пачки номеров.
    Возвращает поля PlateInfo (номер, цвет, владелец, телефон, марка, тип, примечание).

    Args:
        camera_id (str):
        body (PlateDetailsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        PlateDetailsResponse | ProblemDetails
    """

    return sync_detailed(
        camera_id=camera_id,
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    camera_id: str,
    *,
    client: AuthenticatedClient | Client,
    body: PlateDetailsRequest,
) -> Response[PlateDetailsResponse | ProblemDetails]:
    """Детали номеров по их идентификаторам

     Выполняет запрос AddedPlates/GetById к камере для пачки номеров.
    Возвращает поля PlateInfo (номер, цвет, владелец, телефон, марка, тип, примечание).

    Args:
        camera_id (str):
        body (PlateDetailsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[PlateDetailsResponse | ProblemDetails]
    """

    kwargs = _get_kwargs(
        camera_id=camera_id,
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    camera_id: str,
    *,
    client: AuthenticatedClient | Client,
    body: PlateDetailsRequest,
) -> PlateDetailsResponse | ProblemDetails | None:
    """Детали номеров по их идентификаторам

     Выполняет запрос AddedPlates/GetById к камере для пачки номеров.
    Возвращает поля PlateInfo (номер, цвет, владелец, телефон, марка, тип, примечание).

    Args:
        camera_id (str):
        body (PlateDetailsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        PlateDetailsResponse | ProblemDetails
    """

    return (
        await asyncio_detailed(
            camera_id=camera_id,
            client=client,
            body=body,
        )
    ).parsed
