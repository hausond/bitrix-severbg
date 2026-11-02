from enum import StrEnum


class JournalEntryState(StrEnum):
    DONE = "done"
    STARTED = "started"

    def __str__(self) -> str:
        return str(self.value)
