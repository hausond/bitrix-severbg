from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.import_file_ref import ImportFileRef


T = TypeVar("T", bound="BackupResult")


@_attrs_define
class BackupResult:
    """
    Attributes:
        ok (bool):
        file (str):
        sha256 (str):
        cameras_ok (int):
        plates_total (int):
        dir_ (str):
        import_dir (str):
        import_files (list[ImportFileRef]):
        keep (int):
        removed_old (list[str]):
    """

    ok: bool
    file: str
    sha256: str
    cameras_ok: int
    plates_total: int
    dir_: str
    import_dir: str
    import_files: list[ImportFileRef]
    keep: int
    removed_old: list[str]
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        ok = self.ok

        file = self.file

        sha256 = self.sha256

        cameras_ok = self.cameras_ok

        plates_total = self.plates_total

        dir_ = self.dir_

        import_dir = self.import_dir

        import_files = []
        for import_files_item_data in self.import_files:
            import_files_item = import_files_item_data.to_dict()
            import_files.append(import_files_item)

        keep = self.keep

        removed_old = self.removed_old

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "ok": ok,
                "file": file,
                "sha256": sha256,
                "cameras_ok": cameras_ok,
                "plates_total": plates_total,
                "dir": dir_,
                "import_dir": import_dir,
                "import_files": import_files,
                "keep": keep,
                "removed_old": removed_old,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.import_file_ref import ImportFileRef  # noqa: PLC0415

        d = dict(src_dict)
        ok = d.pop("ok")

        file = d.pop("file")

        sha256 = d.pop("sha256")

        cameras_ok = d.pop("cameras_ok")

        plates_total = d.pop("plates_total")

        dir_ = d.pop("dir")

        import_dir = d.pop("import_dir")

        import_files = []
        _import_files = d.pop("import_files")
        for import_files_item_data in _import_files:
            import_files_item = ImportFileRef.from_dict(import_files_item_data)

            import_files.append(import_files_item)

        keep = d.pop("keep")

        removed_old = cast(list[str], d.pop("removed_old"))

        backup_result = cls(
            ok=ok,
            file=file,
            sha256=sha256,
            cameras_ok=cameras_ok,
            plates_total=plates_total,
            dir_=dir_,
            import_dir=import_dir,
            import_files=import_files,
            keep=keep,
            removed_old=removed_old,
        )

        backup_result.additional_properties = d
        return backup_result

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
