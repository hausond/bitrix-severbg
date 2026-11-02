from http import HTTPStatus
from typing import Any
from uuid import UUID

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.problem_details import ProblemDetails
from ...models.test_contact_create import TestContactCreate
from ...models.test_object import TestObject
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: TestContactCreate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["Idempotency-Key"] = idempotency_key

    if not isinstance(x_request_id, Unset):
        headers["X-Request-ID"] = x_request_id

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/test/contacts",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ProblemDetails | TestObject | None:
    if response.status_code == 201:
        response_201 = TestObject.from_dict(response.json())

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
) -> Response[ProblemDetails | TestObject]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: TestContactCreate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> Response[ProblemDetails | TestObject]:
    """Создать тестовый контакт

     `crm.contact.add`; контакт заносится в реестр тестовых объектов шлюза.

    Защиты: только при `BITRIX_GW_TEST_OBJECTS=on` и по политике вызывающего, иначе `403
    forbidden_by_guard`.
    Повторов нет; неоднозначный исход — `504 outcome_unknown`. Ключ идемпотентности хранится не меньше
    24 ч.
    Тело не логируется.

    ФИО, email и комментарий в запросе — только выдуманные. ФИО настоящего человека — только через
    `copy_name_from_deal_id`: шлюз сам берёт ФИО первого контакта сделки из списка
    `BITRIX_GW_TEST_SOURCE_DEALS`
    (другая сделка — `403 forbidden_by_guard`, сделки нет — `404 deal_not_found`, у сделки нет контакта
    —
    `400 validation_failed`); ФИО не логируется и в ответ не попадает. После проверки тестовые контакты
    удаляются (`DELETE /v1/test/contacts/{contact_id}`).

    Args:
        idempotency_key (str):
        x_request_id (UUID | Unset):
        body (TestContactCreate): Тестовый контакт. ФИО — либо выдуманное (`name` и `last_name`
            обязательны), либо копия ФИО первого контакта
            сделки из `BITRIX_GW_TEST_SOURCE_DEALS` (`copy_name_from_deal_id`, тогда `name`,
            `second_name`, `last_name`
            не передаются). Email и комментарий — только выдуманные.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ProblemDetails | TestObject]
    """

    kwargs = _get_kwargs(
        body=body,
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
    body: TestContactCreate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> ProblemDetails | TestObject | None:
    """Создать тестовый контакт

     `crm.contact.add`; контакт заносится в реестр тестовых объектов шлюза.

    Защиты: только при `BITRIX_GW_TEST_OBJECTS=on` и по политике вызывающего, иначе `403
    forbidden_by_guard`.
    Повторов нет; неоднозначный исход — `504 outcome_unknown`. Ключ идемпотентности хранится не меньше
    24 ч.
    Тело не логируется.

    ФИО, email и комментарий в запросе — только выдуманные. ФИО настоящего человека — только через
    `copy_name_from_deal_id`: шлюз сам берёт ФИО первого контакта сделки из списка
    `BITRIX_GW_TEST_SOURCE_DEALS`
    (другая сделка — `403 forbidden_by_guard`, сделки нет — `404 deal_not_found`, у сделки нет контакта
    —
    `400 validation_failed`); ФИО не логируется и в ответ не попадает. После проверки тестовые контакты
    удаляются (`DELETE /v1/test/contacts/{contact_id}`).

    Args:
        idempotency_key (str):
        x_request_id (UUID | Unset):
        body (TestContactCreate): Тестовый контакт. ФИО — либо выдуманное (`name` и `last_name`
            обязательны), либо копия ФИО первого контакта
            сделки из `BITRIX_GW_TEST_SOURCE_DEALS` (`copy_name_from_deal_id`, тогда `name`,
            `second_name`, `last_name`
            не передаются). Email и комментарий — только выдуманные.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ProblemDetails | TestObject
    """

    return sync_detailed(
        client=client,
        body=body,
        idempotency_key=idempotency_key,
        x_request_id=x_request_id,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: TestContactCreate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> Response[ProblemDetails | TestObject]:
    """Создать тестовый контакт

     `crm.contact.add`; контакт заносится в реестр тестовых объектов шлюза.

    Защиты: только при `BITRIX_GW_TEST_OBJECTS=on` и по политике вызывающего, иначе `403
    forbidden_by_guard`.
    Повторов нет; неоднозначный исход — `504 outcome_unknown`. Ключ идемпотентности хранится не меньше
    24 ч.
    Тело не логируется.

    ФИО, email и комментарий в запросе — только выдуманные. ФИО настоящего человека — только через
    `copy_name_from_deal_id`: шлюз сам берёт ФИО первого контакта сделки из списка
    `BITRIX_GW_TEST_SOURCE_DEALS`
    (другая сделка — `403 forbidden_by_guard`, сделки нет — `404 deal_not_found`, у сделки нет контакта
    —
    `400 validation_failed`); ФИО не логируется и в ответ не попадает. После проверки тестовые контакты
    удаляются (`DELETE /v1/test/contacts/{contact_id}`).

    Args:
        idempotency_key (str):
        x_request_id (UUID | Unset):
        body (TestContactCreate): Тестовый контакт. ФИО — либо выдуманное (`name` и `last_name`
            обязательны), либо копия ФИО первого контакта
            сделки из `BITRIX_GW_TEST_SOURCE_DEALS` (`copy_name_from_deal_id`, тогда `name`,
            `second_name`, `last_name`
            не передаются). Email и комментарий — только выдуманные.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ProblemDetails | TestObject]
    """

    kwargs = _get_kwargs(
        body=body,
        idempotency_key=idempotency_key,
        x_request_id=x_request_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: TestContactCreate,
    idempotency_key: str,
    x_request_id: UUID | Unset = UNSET,
) -> ProblemDetails | TestObject | None:
    """Создать тестовый контакт

     `crm.contact.add`; контакт заносится в реестр тестовых объектов шлюза.

    Защиты: только при `BITRIX_GW_TEST_OBJECTS=on` и по политике вызывающего, иначе `403
    forbidden_by_guard`.
    Повторов нет; неоднозначный исход — `504 outcome_unknown`. Ключ идемпотентности хранится не меньше
    24 ч.
    Тело не логируется.

    ФИО, email и комментарий в запросе — только выдуманные. ФИО настоящего человека — только через
    `copy_name_from_deal_id`: шлюз сам берёт ФИО первого контакта сделки из списка
    `BITRIX_GW_TEST_SOURCE_DEALS`
    (другая сделка — `403 forbidden_by_guard`, сделки нет — `404 deal_not_found`, у сделки нет контакта
    —
    `400 validation_failed`); ФИО не логируется и в ответ не попадает. После проверки тестовые контакты
    удаляются (`DELETE /v1/test/contacts/{contact_id}`).

    Args:
        idempotency_key (str):
        x_request_id (UUID | Unset):
        body (TestContactCreate): Тестовый контакт. ФИО — либо выдуманное (`name` и `last_name`
            обязательны), либо копия ФИО первого контакта
            сделки из `BITRIX_GW_TEST_SOURCE_DEALS` (`copy_name_from_deal_id`, тогда `name`,
            `second_name`, `last_name`
            не передаются). Email и комментарий — только выдуманные.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ProblemDetails | TestObject
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
            idempotency_key=idempotency_key,
            x_request_id=x_request_id,
        )
    ).parsed
