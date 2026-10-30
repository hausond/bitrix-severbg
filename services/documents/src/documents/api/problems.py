"""Ошибки RFC 9457 (application/problem+json) с кодами стандарта §6.4."""

import json

PROBLEM_JSON = "application/problem+json"


class ProblemError(Exception):
    """Ошибка, которая отдаётся вызывающему как problem+json."""

    def __init__(
        self,
        status: int,
        code: str,
        title: str,
        detail: str | None = None,
        param: str | None = None,
        headers: dict[str, str] | None = None,
    ) -> None:
        super().__init__(code)
        self.status = status
        self.code = code
        self.title = title
        self.detail = detail
        self.param = param
        self.headers = headers or {}


def validation_failed(detail: str, param: str | None = None) -> ProblemError:
    return ProblemError(400, "validation_failed", "Неверный запрос", detail, param)


def unauthorized() -> ProblemError:
    return ProblemError(
        401, "unauthorized", "Требуется авторизация", headers={"WWW-Authenticate": "Bearer"}
    )


def payload_too_large(limit_mb: int) -> ProblemError:
    return ProblemError(
        413, "payload_too_large", "Файл слишком большой", f"файл больше {limit_mb} МБ", "body"
    )


def internal(error_type: str) -> ProblemError:
    # В detail — только тип исключения: текст может содержать фрагменты данных.
    return ProblemError(500, "internal", "Внутренняя ошибка", error_type)


def body(problem: ProblemError, request_id: str | None) -> bytes:
    out: dict[str, object] = {
        "type": "about:blank",
        "title": problem.title,
        "status": problem.status,
        "code": problem.code,
    }
    if problem.detail is not None:
        out["detail"] = problem.detail
    if problem.param is not None:
        out["param"] = problem.param
    if request_id:
        out["request_id"] = request_id
    return json.dumps(out, ensure_ascii=False).encode("utf-8")
