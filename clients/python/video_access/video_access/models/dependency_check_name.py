from enum import StrEnum


class DependencyCheckName(StrEnum):
    BITRIX_GATEWAY = "bitrix-gateway"
    DB = "db"
    DOCUMENTS = "documents"
    IPEYE_GATEWAY = "ipeye-gateway"

    def __str__(self) -> str:
        return str(self.value)
