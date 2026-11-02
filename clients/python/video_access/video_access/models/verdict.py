from enum import StrEnum


class Verdict(StrEnum):
    PASS = "PASS"
    REVIEW = "REVIEW"

    def __str__(self) -> str:
        return str(self.value)
