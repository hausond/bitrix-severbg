from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.plate_operation_request import PlateOperationRequest
from ...models.plate_operation_result import PlateOperationResult
from ...models.problem_details import ProblemDetails
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: PlateOperationRequest,
    x_request_id: str | Unset = UNSET,
    idempotency_key: str,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/plate-operations",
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

    if response.status_code == 409:
        response_409 = ProblemDetails.from_dict(response.json())

        return response_409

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
    *,
    client: AuthenticatedClient | Client,
    body: PlateOperationRequest,
    x_request_id: str | Unset = UNSET,
    idempotency_key: str,
) -> Response[PlateOperationResult | ProblemDetails]:
    """Ручная операция с номером на камере

     Добавить, удалить или заменить номер (запись в камеру — через адаптер Redline с его защитами). Итог
    операции (в том числе отказ камеры) — в теле `200`: `ok`, `result`, `message`; операция пишется в
    журнал операций. Ключ, например, `panel:plate-op:<X-Request-ID запроса панели>`.

    Args:
        x_request_id (str | Unset):
        idempotency_key (str):
        body (PlateOperationRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[PlateOperationResult | ProblemDetails]
    """

    kwargs = _get_kwargs(
        body=body,
        x_request_id=x_request_id,
        idempotency_key=idempotency_key,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    body: PlateOperationRequest,
    x_request_id: str | Unset = UNSET,
    idempotency_key: str,
) -> PlateOperationResult | ProblemDetails | None:
    """Ручная операция с номером на камере

     Добавить, удалить или заменить номер (запись в камеру — через адаптер Redline с его защитами). Итог
    операции (в том числе отказ камеры) — в теле `200`: `ok`, `result`, `message`; операция пишется в
    журнал операций. Ключ, например, `panel:plate-op:<X-Request-ID запроса панели>`.

    Args:
        x_request_id (str | Unset):
        idempotency_key (str):
        body (PlateOperationRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        PlateOperationResult | ProblemDetails
    """

    return sync_detailed(
        client=client,
        body=body,
        x_request_id=x_request_id,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: PlateOperationRequest,
    x_request_id: str | Unset = UNSET,
    idempotency_key: str,
) -> Response[PlateOperationResult | ProblemDetails]:
    """Ручная операция с номером на камере

     Добавить, удалить или заменить номер (запись в камеру — через адаптер Redline с его защитами). Итог
    операции (в том числе отказ камеры) — в теле `200`: `ok`, `result`, `message`; операция пишется в
    журнал операций. Ключ, например, `panel:plate-op:<X-Request-ID запроса панели>`.

    Args:
        x_request_id (str | Unset):
        idempotency_key (str):
        body (PlateOperationRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[PlateOperationResult | ProblemDetails]
    """

    kwargs = _get_kwargs(
        body=body,
        x_request_id=x_request_id,
        idempotency_key=idempotency_key,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: PlateOperationRequest,
    x_request_id: str | Unset = UNSET,
    idempotency_key: str,
) -> PlateOperationResult | ProblemDetails | None:
    """Ручная операция с номером на камере

     Добавить, удалить или заменить номер (запись в камеру — через адаптер Redline с его защитами). Итог
    операции (в том числе отказ камеры) — в теле `200`: `ok`, `result`, `message`; операция пишется в
    журнал операций. Ключ, например, `panel:plate-op:<X-Request-ID запроса панели>`.

    Args:
        x_request_id (str | Unset):
        idempotency_key (str):
        body (PlateOperationRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        PlateOperationResult | ProblemDetails
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
            x_request_id=x_request_id,
            idempotency_key=idempotency_key,
        )
    ).parsed
