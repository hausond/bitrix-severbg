"""Определение роли развёртывания машины (dev, reference, production).

Совместим с libs/go/deployrole (§4 docs/architecture.md):
- чтение роли из файла DEPLOY_ROLE_FILE (по умолчанию
  %ProgramData%\\bitrix-auto\\deploy-role на Windows,
  /etc/bitrix-auto/deploy-role на Linux);
- допускается UTF-8 BOM, пробелы, перевод строки;
- если файла нет, он не читается или содержит не reference и не production —
  возвращается роль dev с предупреждением;
- allows_live_all: только reference и production.
"""

from __future__ import annotations

import os
import sys
from collections.abc import Mapping
from dataclasses import dataclass
from enum import StrEnum
from pathlib import Path


class DeployRole(StrEnum):
    DEV = "dev"
    REFERENCE = "reference"
    PRODUCTION = "production"


ENV_FILE = "DEPLOY_ROLE_FILE"
MAX_FILE_BYTES = 256


@dataclass(frozen=True, slots=True)
class DeployRoleResult:
    role: DeployRole
    path: Path
    warning: str = ""

    @property
    def allows_live_all(self) -> bool:
        return self.role in (DeployRole.REFERENCE, DeployRole.PRODUCTION)


def default_role_path(
    system_name: str | None = None,
    environ: Mapping[str, str] | None = None,
) -> Path:
    env = os.environ if environ is None else environ
    sys_name = sys.platform if system_name is None else system_name
    if sys_name == "win32":
        prog_data = env.get("ProgramData", "").strip() or r"C:\ProgramData"
        return Path(prog_data) / "bitrix-auto" / "deploy-role"
    return Path("/etc/bitrix-auto/deploy-role")


def parse_role(content: bytes) -> tuple[DeployRole, bool]:
    if len(content) > MAX_FILE_BYTES:
        return DeployRole.DEV, False
    if content.startswith(b"\xef\xbb\xbf"):
        content = content[3:]
    text = content.decode("utf-8", errors="replace").strip()
    if text == DeployRole.REFERENCE.value:
        return DeployRole.REFERENCE, True
    if text == DeployRole.PRODUCTION.value:
        return DeployRole.PRODUCTION, True
    return DeployRole.DEV, False


def load_deploy_role(
    environ: Mapping[str, str] | None = None,
) -> DeployRoleResult:
    env = os.environ if environ is None else environ
    env_path = env.get(ENV_FILE, "").strip()
    path = Path(env_path) if env_path else default_role_path(environ=env)

    if not path.is_file():
        return DeployRoleResult(
            role=DeployRole.DEV,
            path=path,
            warning="файла роли машины нет — роль dev",
        )

    try:
        with path.open("rb") as fh:
            content = fh.read(MAX_FILE_BYTES + 1)
    except OSError:
        return DeployRoleResult(
            role=DeployRole.DEV,
            path=path,
            warning="файл роли машины не читается — роль dev",
        )

    role, ok = parse_role(content)
    if not ok:
        return DeployRoleResult(
            role=DeployRole.DEV,
            path=path,
            warning="в файле роли машины не reference и не production — роль dev",
        )

    return DeployRoleResult(role=role, path=path)
