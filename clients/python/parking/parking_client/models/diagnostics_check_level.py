from enum import StrEnum


class DiagnosticsCheckLevel(StrEnum):
    ERROR = "error"
    OK = "ok"
    WARN = "warn"

    def __str__(self) -> str:
        return str(self.value)
