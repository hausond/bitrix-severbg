from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.deploy_role import DeployRole
from ..models.mode import Mode
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.cycle_info import CycleInfo
    from ..models.dependency_check import DependencyCheck
    from ..models.service_status_requests_by_status import ServiceStatusRequestsByStatus
    from ..models.service_status_requests_by_verdict import ServiceStatusRequestsByVerdict


T = TypeVar("T", bound="ServiceStatus")


@_attrs_define
class ServiceStatus:
    """
    Attributes:
        mode (Mode): Теневой режим (изменения только в журнале) или боевой. `live` на машине с ролью `dev` — только для
            тестовых
            сделок (живая проверка), остальные сделки того же запуска обрабатываются в тени.
        requests_by_status (ServiceStatusRequestsByStatus): Число заявок по статусам (ключ — статус).
        requests_by_verdict (ServiceStatusRequestsByVerdict): Число заявок по вердиктам (ключ — `PASS` или `REVIEW`).
        dependencies (list[DependencyCheck]):
        deploy_role (DeployRole | Unset): Роль машины — файл вне репозитория (путь — `DEPLOY_ROLE_FILE`, по умолчанию
            `%ProgramData%\\bitrix-auto\\deploy-role` на Windows и `/etc/bitrix-auto/deploy-role` на Linux) с одним словом
            `reference` или `production`. Нет файла или в нём другое — `dev`: боевой режим по всем сделкам и запись
            шлюзов `all` запрещены (режимы записи `off`, `test_objects`, `test_logins` разрешены везде).
        last_cycle (CycleInfo | Unset): Последний цикл обработки.
        cycle_queued (bool | Unset): Поставлен внеочередной цикл.
    """

    mode: Mode
    requests_by_status: ServiceStatusRequestsByStatus
    requests_by_verdict: ServiceStatusRequestsByVerdict
    dependencies: list[DependencyCheck]
    deploy_role: DeployRole | Unset = UNSET
    last_cycle: CycleInfo | Unset = UNSET
    cycle_queued: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        mode = self.mode.value

        requests_by_status = self.requests_by_status.to_dict()

        requests_by_verdict = self.requests_by_verdict.to_dict()

        dependencies = []
        for dependencies_item_data in self.dependencies:
            dependencies_item = dependencies_item_data.to_dict()
            dependencies.append(dependencies_item)

        deploy_role: str | Unset = UNSET
        if not isinstance(self.deploy_role, Unset):
            deploy_role = self.deploy_role.value

        last_cycle: dict[str, Any] | Unset = UNSET
        if not isinstance(self.last_cycle, Unset):
            last_cycle = self.last_cycle.to_dict()

        cycle_queued = self.cycle_queued

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "mode": mode,
                "requests_by_status": requests_by_status,
                "requests_by_verdict": requests_by_verdict,
                "dependencies": dependencies,
            }
        )
        if deploy_role is not UNSET:
            field_dict["deploy_role"] = deploy_role
        if last_cycle is not UNSET:
            field_dict["last_cycle"] = last_cycle
        if cycle_queued is not UNSET:
            field_dict["cycle_queued"] = cycle_queued

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.cycle_info import CycleInfo  # noqa: PLC0415
        from ..models.dependency_check import DependencyCheck  # noqa: PLC0415
        from ..models.service_status_requests_by_status import ServiceStatusRequestsByStatus  # noqa: PLC0415
        from ..models.service_status_requests_by_verdict import ServiceStatusRequestsByVerdict  # noqa: PLC0415

        d = dict(src_dict)
        mode = Mode(d.pop("mode"))

        requests_by_status = ServiceStatusRequestsByStatus.from_dict(d.pop("requests_by_status"))

        requests_by_verdict = ServiceStatusRequestsByVerdict.from_dict(d.pop("requests_by_verdict"))

        dependencies = []
        _dependencies = d.pop("dependencies")
        for dependencies_item_data in _dependencies:
            dependencies_item = DependencyCheck.from_dict(dependencies_item_data)

            dependencies.append(dependencies_item)

        _deploy_role = d.pop("deploy_role", UNSET)
        deploy_role: DeployRole | Unset
        if isinstance(_deploy_role, Unset):
            deploy_role = UNSET
        else:
            deploy_role = DeployRole(_deploy_role)

        _last_cycle = d.pop("last_cycle", UNSET)
        last_cycle: CycleInfo | Unset
        if isinstance(_last_cycle, Unset):
            last_cycle = UNSET
        else:
            last_cycle = CycleInfo.from_dict(_last_cycle)

        cycle_queued = d.pop("cycle_queued", UNSET)

        service_status = cls(
            mode=mode,
            requests_by_status=requests_by_status,
            requests_by_verdict=requests_by_verdict,
            dependencies=dependencies,
            deploy_role=deploy_role,
            last_cycle=last_cycle,
            cycle_queued=cycle_queued,
        )

        service_status.additional_properties = d
        return service_status

    @property
    def additional_keys(self) -> list[str]:
        return list(self.additional_properties.keys())

    def __getitem__(self, key: str) -> Any:
        return self.additional_properties[key]

    def __setitem__(self, key: str, value: Any) -> None:
        self.additional_properties[key] = value

    def __delitem__(self, key: str) -> None:
        del self.additional_properties[key]

    def __contains__(self, key: str) -> bool:
        return key in self.additional_properties
