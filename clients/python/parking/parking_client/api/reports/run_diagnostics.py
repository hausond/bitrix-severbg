from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.diagnostics_report import DiagnosticsReport
from ...models.problem_details import ProblemDetails
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    x_request_id: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/diagnostics",
    }

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> DiagnosticsReport | ProblemDetails | None:
    if response.status_code == 200:
        response_200 = DiagnosticsReport.from_dict(response.json())

        return response_200

    if response.status_code == 401:
        response_401 = ProblemDetails.from_dict(response.json())

        return response_401

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[DiagnosticsReport | ProblemDetails]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    x_request_id: str | Unset = UNSET,
) -> Response[DiagnosticsReport | ProblemDetails]:
    """Самодиагностика перед включением автодобавления

     Только чтение: база, Битрикс24 (права, воронка, очередь `C1:NEW`, запись стадии разрешена), камеры,
    сопоставление паркингов камерам, теневой режим. В режиме `B24_TRANSPORT=gateway` право `crm`
    проверяется
    чтением справочника воронок через `bitrix-gateway` (`crm.category.list` требует `crm`).

    Args:
        x_request_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[DiagnosticsReport | ProblemDetails]
    """

    kwargs = _get_kwargs(
        x_request_id=x_request_id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    x_request_id: str | Unset = UNSET,
) -> DiagnosticsReport | ProblemDetails | None:
    """Самодиагностика перед включением автодобавления

     Только чтение: база, Битрикс24 (права, воронка, очередь `C1:NEW`, запись стадии разрешена), камеры,
    сопоставление паркингов камерам, теневой режим. В режиме `B24_TRANSPORT=gateway` право `crm`
    проверяется
    чтением справочника воронок через `bitrix-gateway` (`crm.category.list` требует `crm`).

    Args:
        x_request_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        DiagnosticsReport | ProblemDetails
    """

    return sync_detailed(
        client=client,
        x_request_id=x_request_id,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    x_request_id: str | Unset = UNSET,
) -> Response[DiagnosticsReport | ProblemDetails]:
    """Самодиагностика перед включением автодобавления

     Только чтение: база, Битрикс24 (права, воронка, очередь `C1:NEW`, запись стадии разрешена), камеры,
    сопоставление паркингов камерам, теневой режим. В режиме `B24_TRANSPORT=gateway` право `crm`
    проверяется
    чтением справочника воронок через `bitrix-gateway` (`crm.category.list` требует `crm`).

    Args:
        x_request_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[DiagnosticsReport | ProblemDetails]
    """

    kwargs = _get_kwargs(
        x_request_id=x_request_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    x_request_id: str | Unset = UNSET,
) -> DiagnosticsReport | ProblemDetails | None:
    """Самодиагностика перед включением автодобавления

     Только чтение: база, Битрикс24 (права, воронка, очередь `C1:NEW`, запись стадии разрешена), камеры,
    сопоставление паркингов камерам, теневой режим. В режиме `B24_TRANSPORT=gateway` право `crm`
    проверяется
    чтением справочника воронок через `bitrix-gateway` (`crm.category.list` требует `crm`).

    Args:
        x_request_id (str | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        DiagnosticsReport | ProblemDetails
    """

    return (
        await asyncio_detailed(
            client=client,
            x_request_id=x_request_id,
        )
    ).parsed
