from enum import StrEnum


class PlateOperationRequestOp(StrEnum):
    ADD = "add"
    CHANGE = "change"
    REMOVE = "remove"

    def __str__(self) -> str:
        return str(self.value)
