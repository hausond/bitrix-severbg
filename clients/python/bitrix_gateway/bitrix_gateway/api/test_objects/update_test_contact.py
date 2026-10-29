from http import HTTPStatus
from typing import Any
from urllib.parse import quote
from uuid import UUID

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.problem_details import ProblemDetails
from ...models.test_contact_update import TestContactUpdate
from ...models.test_object import TestObject
from ...types import UNSET, Response, Unset


def _get_kwargs(
    contact_id: int,
    *,
    body: TestContactUpdate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["Idempotency-Key"] = idempotency_key

    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/v1/test/contacts/{contact_id}".format(
            contact_id=quote(str(contact_id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ProblemDetails | TestObject | None:
    if response.status_code == 200:
        response_200 = TestObject.from_dict(response.json())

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

    if response.status_code == 409:
        response_409 = ProblemDetails.from_dict(response.json())

        return response_409

    if response.status_code == 429:
        response_429 = ProblemDetails.from_dict(response.json())

        return response_429

    if response.status_code == 500:
        response_500 = ProblemDetails.from_dict(response.json())

        return response_500

    if response.status_code == 502:
        response_502 = ProblemDetails.from_dict(response.json())

        return response_502

    if response.status_code == 504:
        response_504 = ProblemDetails.from_dict(response.json())

        return response_504

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[ProblemDetails | TestObject]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    contact_id: int,
    *,
    client: AuthenticatedClient | Client,
    body: TestContactUpdate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> Response[ProblemDetails | TestObject]:
    """Изменить email тестового контакта

     `crm.contact.update` (только `EMAIL`): первое текущее значение получает новый адрес, остальные
    удаляются.

    Защиты: `BITRIX_GW_TEST_OBJECTS=on`, политика вызывающего, контакт — из реестра тестовых объектов.
    Повторов нет; неоднозначный исход — `504 outcome_unknown`. Ключ идемпотентности хранится не меньше
    24 ч.
    Тело не логируется.

    Args:
        contact_id (int):
        idempotency_key (str):
        x_request_id (UUID | Unset):
        body (TestContactUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ProblemDetails | TestObject]
    """

    kwargs = _get_kwargs(
        contact_id=contact_id,
        body=body,
        idempotency_key=idempotency_key,
        x_request_id=x_request_id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    contact_id: int,
    *,
    client: AuthenticatedClient | Client,
    body: TestContactUpdate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> ProblemDetails | TestObject | None:
    """Изменить email тестового контакта

     `crm.contact.update` (только `EMAIL`): первое текущее значение получает новый адрес, остальные
    удаляются.

    Защиты: `BITRIX_GW_TEST_OBJECTS=on`, политика вызывающего, контакт — из реестра тестовых объектов.
    Повторов нет; неоднозначный исход — `504 outcome_unknown`. Ключ идемпотентности хранится не меньше
    24 ч.
    Тело не логируется.

    Args:
        contact_id (int):
        idempotency_key (str):
        x_request_id (UUID | Unset):
        body (TestContactUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ProblemDetails | TestObject
    """

    return sync_detailed(
        contact_id=contact_id,
        client=client,
        body=body,
        idempotency_key=idempotency_key,
        x_request_id=x_request_id,
    ).parsed


async def asyncio_detailed(
    contact_id: int,
    *,
    client: AuthenticatedClient | Client,
    body: TestContactUpdate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> Response[ProblemDetails | TestObject]:
    """Изменить email тестового контакта

     `crm.contact.update` (только `EMAIL`): первое текущее значение получает новый адрес, остальные
    удаляются.

    Защиты: `BITRIX_GW_TEST_OBJECTS=on`, политика вызывающего, контакт — из реестра тестовых объектов.
    Повторов нет; неоднозначный исход — `504 outcome_unknown`. Ключ идемпотентности хранится не меньше
    24 ч.
    Тело не логируется.

    Args:
        contact_id (int):
        idempotency_key (str):
        x_request_id (UUID | Unset):
        body (TestContactUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ProblemDetails | TestObject]
    """

    kwargs = _get_kwargs(
        contact_id=contact_id,
        body=body,
        idempotency_key=idempotency_key,
        x_request_id=x_request_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    contact_id: int,
    *,
    client: AuthenticatedClient | Client,
    body: TestContactUpdate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> ProblemDetails | TestObject | None:
    """Изменить email тестового контакта

     `crm.contact.update` (только `EMAIL`): первое текущее значение получает новый адрес, остальные
    удаляются.

    Защиты: `BITRIX_GW_TEST_OBJECTS=on`, политика вызывающего, контакт — из реестра тестовых объектов.
    Повторов нет; неоднозначный исход — `504 outcome_unknown`. Ключ идемпотентности хранится не меньше
    24 ч.
    Тело не логируется.

    Args:
        contact_id (int):
        idempotency_key (str):
        x_request_id (UUID | Unset):
        body (TestContactUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ProblemDetails | TestObject
    """

    return (
        await asyncio_detailed(
            contact_id=contact_id,
            client=client,
            body=body,
            idempotency_key=idempotency_key,
            x_request_id=x_request_id,
        )
    ).parsed
