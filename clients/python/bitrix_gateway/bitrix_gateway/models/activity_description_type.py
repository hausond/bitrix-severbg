from enum import StrEnum


class ActivityDescriptionType(StrEnum):
    BBCODE = "bbcode"
    HTML = "html"
    TEXT = "text"

    def __str__(self) -> str:
        return str(self.value)
