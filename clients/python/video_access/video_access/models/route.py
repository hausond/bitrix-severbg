from enum import StrEnum


class Route(StrEnum):
    AUTO = "auto"
    RESIDENT = "resident"
    STAFF = "staff"

    def __str__(self) -> str:
        return str(self.value)
