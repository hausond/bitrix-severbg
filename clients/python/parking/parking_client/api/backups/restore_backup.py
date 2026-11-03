from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.problem_details import ProblemDetails
from ...models.restore_request import RestoreRequest
from ...models.restore_result import RestoreResult
from ...types import UNSET, Response, Unset


def _get_kwargs(
    file_name: str,
    *,
    body: RestoreRequest,
    x_request_id: str | Unset = UNSET,
    idempotency_key: str,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    headers["Idempotency-Key"] = idempotency_key

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/backups/{file_name}/restore".format(
            file_name=quote(str(file_name), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ProblemDetails | RestoreResult | None:
    if response.status_code == 200:
        response_200 = RestoreResult.from_dict(response.json())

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

    if response.status_code == 409:
        response_409 = ProblemDetails.from_dict(response.json())

        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[ProblemDetails | RestoreResult]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    file_name: str,
    *,
    client: AuthenticatedClient | Client,
    body: RestoreRequest,
    x_request_id: str | Unset = UNSET,
    idempotency_key: str,
) -> Response[ProblemDetails | RestoreResult]:
    """Восстановить номера из бэкапа

     По умолчанию — теневой прогон (`dry_run = true`) и только добавление отсутствующих номеров;
    `remove_extra = true` дополнительно удаляет номера, которых нет в бэкапе. Ключ, например,
    `panel:backup-restore:<X-Request-ID запроса панели>`.

    Args:
        file_name (str):
        x_request_id (str | Unset):
        idempotency_key (str):
        body (RestoreRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ProblemDetails | RestoreResult]
    """

    kwargs = _get_kwargs(
        file_name=file_name,
        body=body,
        x_request_id=x_request_id,
        idempotency_key=idempotency_key,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    file_name: str,
    *,
    client: AuthenticatedClient | Client,
    body: RestoreRequest,
    x_request_id: str | Unset = UNSET,
    idempotency_key: str,
) -> ProblemDetails | RestoreResult | None:
    """Восстановить номера из бэкапа

     По умолчанию — теневой прогон (`dry_run = true`) и только добавление отсутствующих номеров;
    `remove_extra = true` дополнительно удаляет номера, которых нет в бэкапе. Ключ, например,
    `panel:backup-restore:<X-Request-ID запроса панели>`.

    Args:
        file_name (str):
        x_request_id (str | Unset):
        idempotency_key (str):
        body (RestoreRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ProblemDetails | RestoreResult
    """

    return sync_detailed(
        file_name=file_name,
        client=client,
        body=body,
        x_request_id=x_request_id,
        idempotency_key=idempotency_key,
    ).parsed


async def asyncio_detailed(
    file_name: str,
    *,
    client: AuthenticatedClient | Client,
    body: RestoreRequest,
    x_request_id: str | Unset = UNSET,
    idempotency_key: str,
) -> Response[ProblemDetails | RestoreResult]:
    """Восстановить номера из бэкапа

     По умолчанию — теневой прогон (`dry_run = true`) и только добавление отсутствующих номеров;
    `remove_extra = true` дополнительно удаляет номера, которых нет в бэкапе. Ключ, например,
    `panel:backup-restore:<X-Request-ID запроса панели>`.

    Args:
        file_name (str):
        x_request_id (str | Unset):
        idempotency_key (str):
        body (RestoreRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ProblemDetails | RestoreResult]
    """

    kwargs = _get_kwargs(
        file_name=file_name,
        body=body,
        x_request_id=x_request_id,
        idempotency_key=idempotency_key,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    file_name: str,
    *,
    client: AuthenticatedClient | Client,
    body: RestoreRequest,
    x_request_id: str | Unset = UNSET,
    idempotency_key: str,
) -> ProblemDetails | RestoreResult | None:
    """Восстановить номера из бэкапа

     По умолчанию — теневой прогон (`dry_run = true`) и только добавление отсутствующих номеров;
    `remove_extra = true` дополнительно удаляет номера, которых нет в бэкапе. Ключ, например,
    `panel:backup-restore:<X-Request-ID запроса панели>`.

    Args:
        file_name (str):
        x_request_id (str | Unset):
        idempotency_key (str):
        body (RestoreRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ProblemDetails | RestoreResult
    """

    return (
        await asyncio_detailed(
            file_name=file_name,
            client=client,
            body=body,
            x_request_id=x_request_id,
            idempotency_key=idempotency_key,
        )
    ).parsed
