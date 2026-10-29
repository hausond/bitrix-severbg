from enum import StrEnum


class ListDealsOrder(StrEnum):
    ID_ASC = "id_asc"
    ID_DESC = "id_desc"

    def __str__(self) -> str:
        return str(self.value)
