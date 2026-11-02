from http import HTTPStatus
from typing import Any
from uuid import UUID

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.cycle_accepted import CycleAccepted
from ...models.problem_details import ProblemDetails
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["Idempotency-Key"] = idempotency_key

    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/cycles",
    }

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> CycleAccepted | ProblemDetails | None:
    if response.status_code == 202:
        response_202 = CycleAccepted.from_dict(response.json())

        return response_202

    if response.status_code == 400:
        response_400 = ProblemDetails.from_dict(response.json())

        return response_400

    if response.status_code == 401:
        response_401 = ProblemDetails.from_dict(response.json())

        return response_401

    if response.status_code == 409:
        response_409 = ProblemDetails.from_dict(response.json())

        return response_409

    if response.status_code == 500:
        response_500 = ProblemDetails.from_dict(response.json())

        return response_500

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[CycleAccepted | ProblemDetails]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> Response[CycleAccepted | ProblemDetails]:
    """Запустить цикл сейчас

     Ставит внеочередной цикл обработки заявок и сразу отвечает `202`; итог — в `GET /v1/status`.
    Цикл выполняется в текущем режиме сервиса (в теневом — изменения только в журнале), все защиты
    записи
    действуют в шлюзах как обычно. Если цикл уже идёт или уже поставлен — `409 conflict`.

    `Idempotency-Key` обязателен: повтор с тем же ключом в течение 24 ч возвращает сохранённый ответ и
    второй
    цикл не ставит. Внешние системы в обработке запроса не вызываются, поэтому `429`, `502` и `504`
    здесь не
    возвращаются — ошибки цикла видны в `last_cycle`. Тело запроса пустое, ничего не логируется.

    Args:
        idempotency_key (str):
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[CycleAccepted | ProblemDetails]
    """

    kwargs = _get_kwargs(
        idempotency_key=idempotency_key,
        x_request_id=x_request_id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> CycleAccepted | ProblemDetails | None:
    """Запустить цикл сейчас

     Ставит внеочередной цикл обработки заявок и сразу отвечает `202`; итог — в `GET /v1/status`.
    Цикл выполняется в текущем режиме сервиса (в теневом — изменения только в журнале), все защиты
    записи
    действуют в шлюзах как обычно. Если цикл уже идёт или уже поставлен — `409 conflict`.

    `Idempotency-Key` обязателен: повтор с тем же ключом в течение 24 ч возвращает сохранённый ответ и
    второй
    цикл не ставит. Внешние системы в обработке запроса не вызываются, поэтому `429`, `502` и `504`
    здесь не
    возвращаются — ошибки цикла видны в `last_cycle`. Тело запроса пустое, ничего не логируется.

    Args:
        idempotency_key (str):
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        CycleAccepted | ProblemDetails
    """

    return sync_detailed(
        client=client,
        idempotency_key=idempotency_key,
        x_request_id=x_request_id,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> Response[CycleAccepted | ProblemDetails]:
    """Запустить цикл сейчас

     Ставит внеочередной цикл обработки заявок и сразу отвечает `202`; итог — в `GET /v1/status`.
    Цикл выполняется в текущем режиме сервиса (в теневом — изменения только в журнале), все защиты
    записи
    действуют в шлюзах как обычно. Если цикл уже идёт или уже поставлен — `409 conflict`.

    `Idempotency-Key` обязателен: повтор с тем же ключом в течение 24 ч возвращает сохранённый ответ и
    второй
    цикл не ставит. Внешние системы в обработке запроса не вызываются, поэтому `429`, `502` и `504`
    здесь не
    возвращаются — ошибки цикла видны в `last_cycle`. Тело запроса пустое, ничего не логируется.

    Args:
        idempotency_key (str):
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[CycleAccepted | ProblemDetails]
    """

    kwargs = _get_kwargs(
        idempotency_key=idempotency_key,
        x_request_id=x_request_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> CycleAccepted | ProblemDetails | None:
    """Запустить цикл сейчас

     Ставит внеочередной цикл обработки заявок и сразу отвечает `202`; итог — в `GET /v1/status`.
    Цикл выполняется в текущем режиме сервиса (в теневом — изменения только в журнале), все защиты
    записи
    действуют в шлюзах как обычно. Если цикл уже идёт или уже поставлен — `409 conflict`.

    `Idempotency-Key` обязателен: повтор с тем же ключом в течение 24 ч возвращает сохранённый ответ и
    второй
    цикл не ставит. Внешние системы в обработке запроса не вызываются, поэтому `429`, `502` и `504`
    здесь не
    возвращаются — ошибки цикла видны в `last_cycle`. Тело запроса пустое, ничего не логируется.

    Args:
        idempotency_key (str):
        x_request_id (UUID | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        CycleAccepted | ProblemDetails
    """

    return (
        await asyncio_detailed(
            client=client,
            idempotency_key=idempotency_key,
            x_request_id=x_request_id,
        )
    ).parsed
