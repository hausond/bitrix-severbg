from enum import StrEnum


class StageSemantics(StrEnum):
    FAILURE = "failure"
    IN_PROGRESS = "in_progress"
    SUCCESS = "success"

    def __str__(self) -> str:
        return str(self.value)
