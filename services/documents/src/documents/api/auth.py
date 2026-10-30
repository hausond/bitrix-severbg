"""Bearer-токены вызывающих: сравнение за постоянное время."""

import hashlib
import hmac

from documents.api.problems import unauthorized


class Authenticator:
    def __init__(self, tokens: dict[str, str]) -> None:
        # Сравниваются хеши: длина постоянна и не выдаёт длину токена.
        self._callers = [
            (caller, hashlib.sha256(token.encode("utf-8")).digest())
            for caller, token in sorted(tokens.items())
        ]

    @property
    def callers(self) -> list[str]:
        return [c for c, _ in self._callers]

    def caller(self, authorization: str | None) -> str:
        """Имя вызывающего по заголовку Authorization; неверный токен — ProblemError 401.

        Перебираются все вызывающие: время не зависит ни от токена, ни от того, чей он.
        """
        scheme, _, token = (authorization or "").strip().partition(" ")
        token = token.strip()
        if scheme.lower() != "bearer" or not token:
            raise unauthorized()
        digest = hashlib.sha256(token.encode("utf-8")).digest()
        found = ""
        for caller, expected in self._callers:
            if hmac.compare_digest(digest, expected):
                found = caller
        if not found:
            raise unauthorized()
        return found
