from http import HTTPStatus
from typing import Any
from urllib.parse import quote
from uuid import UUID

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.email_create import EmailCreate
from ...models.email_sent import EmailSent
from ...models.problem_details import ProblemDetails
from ...types import UNSET, Response, Unset


def _get_kwargs(
    deal_id: int,
    *,
    body: EmailCreate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["Idempotency-Key"] = idempotency_key

    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/deals/{deal_id}/emails".format(
            deal_id=quote(str(deal_id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> EmailSent | ProblemDetails | None:
    if response.status_code == 201:
        response_201 = EmailSent.from_dict(response.json())

        return response_201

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
) -> Response[EmailSent | ProblemDetails]:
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
    body: EmailCreate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> Response[EmailSent | ProblemDetails]:
    """Письмо контакту сделки

     `crm.activity.add` (`TYPE_ID=4`, `DIRECTION=2`, `COMPLETED=Y` — портал отправляет письмо сразу,
    `DESCRIPTION_TYPE=3` — HTML). Отправитель (`MESSAGE_FROM`) и ответственный — из политики
    вызывающего,
    в запросе их нет; копия отправителю выключена (`DISABLE_SENDING_MESSAGE_COPY=Y`).

    Защиты: политика вызывающего, режим записи (`test_objects` — только тестовая сделка и тестовый
    контакт
    из реестра), получатель — контакт этой сделки. Повторов нет; неоднозначный исход — `504
    outcome_unknown`:
    письмо могло уйти, повторять нельзя. Ключ идемпотентности хранится не меньше 24 ч.
    **Тело не логируется**: адрес, тема и текст — ПДн, в письме о доступе — пароль жильца.

    Args:
        deal_id (int):
        idempotency_key (str):
        x_request_id (UUID | Unset):
        body (EmailCreate): Письмо контакту сделки. Все поля — ПДн или пароль, не логируются.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[EmailSent | ProblemDetails]
    """

    kwargs = _get_kwargs(
        deal_id=deal_id,
        body=body,
        idempotency_key=idempotency_key,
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
    body: EmailCreate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> EmailSent | ProblemDetails | None:
    """Письмо контакту сделки

     `crm.activity.add` (`TYPE_ID=4`, `DIRECTION=2`, `COMPLETED=Y` — портал отправляет письмо сразу,
    `DESCRIPTION_TYPE=3` — HTML). Отправитель (`MESSAGE_FROM`) и ответственный — из политики
    вызывающего,
    в запросе их нет; копия отправителю выключена (`DISABLE_SENDING_MESSAGE_COPY=Y`).

    Защиты: политика вызывающего, режим записи (`test_objects` — только тестовая сделка и тестовый
    контакт
    из реестра), получатель — контакт этой сделки. Повторов нет; неоднозначный исход — `504
    outcome_unknown`:
    письмо могло уйти, повторять нельзя. Ключ идемпотентности хранится не меньше 24 ч.
    **Тело не логируется**: адрес, тема и текст — ПДн, в письме о доступе — пароль жильца.

    Args:
        deal_id (int):
        idempotency_key (str):
        x_request_id (UUID | Unset):
        body (EmailCreate): Письмо контакту сделки. Все поля — ПДн или пароль, не логируются.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        EmailSent | ProblemDetails
    """

    return sync_detailed(
        deal_id=deal_id,
        client=client,
        body=body,
        idempotency_key=idempotency_key,
        x_request_id=x_request_id,
    ).parsed


async def asyncio_detailed(
    deal_id: int,
    *,
    client: AuthenticatedClient | Client,
    body: EmailCreate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> Response[EmailSent | ProblemDetails]:
    """Письмо контакту сделки

     `crm.activity.add` (`TYPE_ID=4`, `DIRECTION=2`, `COMPLETED=Y` — портал отправляет письмо сразу,
    `DESCRIPTION_TYPE=3` — HTML). Отправитель (`MESSAGE_FROM`) и ответственный — из политики
    вызывающего,
    в запросе их нет; копия отправителю выключена (`DISABLE_SENDING_MESSAGE_COPY=Y`).

    Защиты: политика вызывающего, режим записи (`test_objects` — только тестовая сделка и тестовый
    контакт
    из реестра), получатель — контакт этой сделки. Повторов нет; неоднозначный исход — `504
    outcome_unknown`:
    письмо могло уйти, повторять нельзя. Ключ идемпотентности хранится не меньше 24 ч.
    **Тело не логируется**: адрес, тема и текст — ПДн, в письме о доступе — пароль жильца.

    Args:
        deal_id (int):
        idempotency_key (str):
        x_request_id (UUID | Unset):
        body (EmailCreate): Письмо контакту сделки. Все поля — ПДн или пароль, не логируются.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[EmailSent | ProblemDetails]
    """

    kwargs = _get_kwargs(
        deal_id=deal_id,
        body=body,
        idempotency_key=idempotency_key,
        x_request_id=x_request_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    deal_id: int,
    *,
    client: AuthenticatedClient | Client,
    body: EmailCreate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> EmailSent | ProblemDetails | None:
    """Письмо контакту сделки

     `crm.activity.add` (`TYPE_ID=4`, `DIRECTION=2`, `COMPLETED=Y` — портал отправляет письмо сразу,
    `DESCRIPTION_TYPE=3` — HTML). Отправитель (`MESSAGE_FROM`) и ответственный — из политики
    вызывающего,
    в запросе их нет; копия отправителю выключена (`DISABLE_SENDING_MESSAGE_COPY=Y`).

    Защиты: политика вызывающего, режим записи (`test_objects` — только тестовая сделка и тестовый
    контакт
    из реестра), получатель — контакт этой сделки. Повторов нет; неоднозначный исход — `504
    outcome_unknown`:
    письмо могло уйти, повторять нельзя. Ключ идемпотентности хранится не меньше 24 ч.
    **Тело не логируется**: адрес, тема и текст — ПДн, в письме о доступе — пароль жильца.

    Args:
        deal_id (int):
        idempotency_key (str):
        x_request_id (UUID | Unset):
        body (EmailCreate): Письмо контакту сделки. Все поля — ПДн или пароль, не логируются.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        EmailSent | ProblemDetails
    """

    return (
        await asyncio_detailed(
            deal_id=deal_id,
            client=client,
            body=body,
            idempotency_key=idempotency_key,
            x_request_id=x_request_id,
        )
    ).parsed
