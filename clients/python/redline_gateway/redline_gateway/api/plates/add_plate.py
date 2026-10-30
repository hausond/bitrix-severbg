from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.plate_create_request import PlateCreateRequest
from ...models.plate_operation_result import PlateOperationResult
from ...models.problem_details import ProblemDetails
from ...types import Response


def _get_kwargs(
    camera_id: str,
    *,
    body: PlateCreateRequest,
    idempotency_key: str,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/cameras/{camera_id}/plates".format(
            camera_id=quote(str(camera_id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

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
    *,
    client: AuthenticatedClient | Client,
    body: PlateCreateRequest,
    idempotency_key: str,
) -> Response[PlateOperationResult | ProblemDetails]:
    """Добавить номер в группу на камере

     Выполняет запрос Plates/Add к камере. Требует Idempotency-Key.
    При наличии номера (код -2) обновляет данные (Plates/Modify) и возвращает успех.

    Args:
        camera_id (str):
        idempotency_key (str):
        body (PlateCreateRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[PlateOperationResult | ProblemDetails]
    """

    kwargs = _get_kwargs(
        camera_id=camera_id,
        body=body,
        idempotency_key=idempotency_key,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    camera_id: str,
    *,
    client: AuthenticatedClient | Client,
    body: PlateCreateRequest,
    idempotency_key: str,
) -> PlateOperationResult | ProblemDetails | None:
    """Добавить номер в группу на камере

     Выполняет запрос Plates/Add к камере. Требует Idempotency-Key.
    При наличии номера (код -2) обновляет данные (Plates/Modify) и возвращает успех.

    Args:
        camera_id (str):
        idempotency_key (str):
        body (PlateCreateRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        PlateOperationResult | ProblemDetails
    """

    return sync_detailed(
        camera_id=camera_id,
        client=client,
        body=body,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    camera_id: str,
    *,
    client: AuthenticatedClient | Client,
    body: PlateCreateRequest,
    idempotency_key: str,
) -> Response[PlateOperationResult | ProblemDetails]:
    """Добавить номер в группу на камере

     Выполняет запрос Plates/Add к камере. Требует Idempotency-Key.
    При наличии номера (код -2) обновляет данные (Plates/Modify) и возвращает успех.

    Args:
        camera_id (str):
        idempotency_key (str):
        body (PlateCreateRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[PlateOperationResult | ProblemDetails]
    """

    kwargs = _get_kwargs(
        camera_id=camera_id,
        body=body,
        idempotency_key=idempotency_key,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    camera_id: str,
    *,
    client: AuthenticatedClient | Client,
    body: PlateCreateRequest,
    idempotency_key: str,
) -> PlateOperationResult | ProblemDetails | None:
    """Добавить номер в группу на камере

     Выполняет запрос Plates/Add к камере. Требует Idempotency-Key.
    При наличии номера (код -2) обновляет данные (Plates/Modify) и возвращает успех.

    Args:
        camera_id (str):
        idempotency_key (str):
        body (PlateCreateRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        PlateOperationResult | ProblemDetails
    """

    return (
        await asyncio_detailed(
            camera_id=camera_id,
            client=client,
            body=body,
            idempotency_key=idempotency_key,
        )
    ).parsed
