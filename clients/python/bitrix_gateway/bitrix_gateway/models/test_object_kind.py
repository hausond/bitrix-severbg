from enum import StrEnum


class TestObjectKind(StrEnum):
    CONTACT = "contact"
    DEAL = "deal"

    def __str__(self) -> str:
        return str(self.value)
