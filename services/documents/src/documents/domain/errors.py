"""Ошибки распознавания, которые видит вызывающий (400 validation_failed)."""


class BadInputError(Exception):
    """Запрос не прошёл проверку: файл не читается, не тот формат или неверный параметр.

    param — часть запроса, которая не прошла проверку: body (файл) или имя параметра.
    Текст — без содержимого файла: только тип исключения и что ожидалось.
    """

    def __init__(self, message: str, param: str = "body") -> None:
        super().__init__(message)
        self.param = param


class EngineDisabledError(BadInputError):
    """Движок не включён в этом процессе (DOCUMENTS_ENGINES)."""

    def __init__(self, engine: str) -> None:
        super().__init__(f"движок {engine} не включён в этом процессе", param="engine")
        self.engine = engine
