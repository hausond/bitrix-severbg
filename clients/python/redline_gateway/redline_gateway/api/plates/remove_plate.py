from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.plate_operation_result import PlateOperationResult
from ...models.problem_details import ProblemDetails
from ...types import UNSET, Response, Unset


def _get_kwargs(
    camera_id: str,
    plate: str,
    *,
    group: int | Unset = 1,
    idempotency_key: str,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["Idempotency-Key"] = idempotency_key

    params: dict[str, Any] = {}

    params["group"] = group

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "delete",
        "url": "/v1/cameras/{camera_id}/plates/{plate}".format(
            camera_id=quote(str(camera_id), safe=""),
            plate=quote(str(plate), safe=""),
        ),
        "params": params,
    }

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> PlateOperationResult | ProblemDetails | None:
    if response.status_code == 200:
        response_200 = PlateOperationResult.from_dict(response.json())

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

    if response.status_code == 500:
        response_500 = ProblemDetails.from_dict(response.json())

        return response_500

    if response.status_code == 502:
        response_502 = ProblemDetails.from_dict(response.json())

        return response_502

    if response.status_code == 503:
        response_503 = ProblemDetails.from_dict(response.json())

        return response_503

    if response.status_code == 504:
        response_504 = ProblemDetails.from_dict(response.json())

        return response_504

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[PlateOperationResult | ProblemDetails]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    camera_id: str,
    plate: str,
    *,
    client: AuthenticatedClient | Client,
    group: int | Unset = 1,
    idempotency_key: str,
) -> Response[PlateOperationResult | ProblemDetails]:
    """Удалить номер из группы на камере

     Выполняет запрос Plates/Remove к камере. Требует Idempotency-Key.
    Удаление отсутствующего номера считается успешным.

    Args:
        camera_id (str):
        plate (str):
        group (int | Unset):  Default: 1.
        idempotency_key (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[PlateOperationResult | ProblemDetails]
    """

    kwargs = _get_kwargs(
        camera_id=camera_id,
        plate=plate,
        group=group,
        idempotency_key=idempotency_key,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    camera_id: str,
    plate: str,
    *,
    client: AuthenticatedClient | Client,
    group: int | Unset = 1,
    idempotency_key: str,
) -> PlateOperationResult | ProblemDetails | None:
    """Удалить номер из группы на камере

     Выполняет запрос Plates/Remove к камере. Требует Idempotency-Key.
    Удаление отсутствующего номера считается успешным.

    Args:
        camera_id (str):
        plate (str):
        group (int | Unset):  Default: 1.
        idempotency_key (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        PlateOperationResult | ProblemDetails
    """

    return sync_detailed(
        camera_id=camera_id,
        plate=plate,
        client=client,
        group=group,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    camera_id: str,
    plate: str,
    *,
    client: AuthenticatedClient | Client,
    group: int | Unset = 1,
    idempotency_key: str,
) -> Response[PlateOperationResult | ProblemDetails]:
    """Удалить номер из группы на камере

     Выполняет запрос Plates/Remove к камере. Требует Idempotency-Key.
    Удаление отсутствующего номера считается успешным.

    Args:
        camera_id (str):
        plate (str):
        group (int | Unset):  Default: 1.
        idempotency_key (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[PlateOperationResult | ProblemDetails]
    """

    kwargs = _get_kwargs(
        camera_id=camera_id,
        plate=plate,
        group=group,
        idempotency_key=idempotency_key,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    camera_id: str,
    plate: str,
    *,
    client: AuthenticatedClient | Client,
    group: int | Unset = 1,
    idempotency_key: str,
) -> PlateOperationResult | ProblemDetails | None:
    """Удалить номер из группы на камере

     Выполняет запрос Plates/Remove к камере. Требует Idempotency-Key.
    Удаление отсутствующего номера считается успешным.

    Args:
        camera_id (str):
        plate (str):
        group (int | Unset):  Default: 1.
        idempotency_key (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        PlateOperationResult | ProblemDetails
    """

    return (
        await asyncio_detailed(
            camera_id=camera_id,
            plate=plate,
            client=client,
            group=group,
            idempotency_key=idempotency_key,
        )
    ).parsed
