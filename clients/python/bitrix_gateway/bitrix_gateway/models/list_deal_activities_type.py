from enum import StrEnum


class ListDealActivitiesType(StrEnum):
    EMAIL = "email"

    def __str__(self) -> str:
        return str(self.value)
