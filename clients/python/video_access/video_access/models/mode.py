from enum import StrEnum


class Mode(StrEnum):
    LIVE = "live"
    SHADOW = "shadow"

    def __str__(self) -> str:
        return str(self.value)
