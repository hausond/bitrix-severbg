from enum import StrEnum


class DeployRole(StrEnum):
    DEV = "dev"
    PRODUCTION = "production"
    REFERENCE = "reference"

    def __str__(self) -> str:
        return str(self.value)
