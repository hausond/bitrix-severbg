#!/usr/bin/env python3
"""
test_env_config.py — тесты кроссплатформенной конфигурации, переменных окружения и Docker-готовности.
(Шаг 5 миграции к целевой архитектуре).
"""

from __future__ import annotations

import os
import tempfile
import unittest
from unittest.mock import MagicMock, patch

HERE = os.path.dirname(os.path.abspath(__file__))

from parking.adapters import cameras
from parking.adapters.b24_client import load_webhook


class TestEnvConfig(unittest.TestCase):
    """Проверка считывания параметров из переменных окружения и .env."""

    def setUp(self) -> None:
        self.orig_env = dict(os.environ)

    def tearDown(self) -> None:
        os.environ.clear()
        os.environ.update(self.orig_env)

    def test_backup_and_import_env_override(self) -> None:
        """Каталоги бэкапов и файлов импорта: PARKING_BACKUP_DIR и PARKING_IMPORT_DIR, иначе — корень сервиса."""
        from parking.config import SERVICE_ROOT, default_dir

        custom_backup = os.path.abspath("/custom/backup/dir")
        custom_import = os.path.abspath("/custom/import/dir")

        with patch.dict(os.environ, {"PARKING_BACKUP_DIR": custom_backup, "PARKING_IMPORT_DIR": custom_import}):
            self.assertEqual(default_dir("PARKING_BACKUP_DIR", "backups-after"), custom_backup)
            self.assertEqual(default_dir("PARKING_IMPORT_DIR", "import-for-camera"), custom_import)
        with patch.dict(os.environ, {"PARKING_BACKUP_DIR": ""}):
            self.assertEqual(default_dir("PARKING_BACKUP_DIR", "backups-after"), str(SERVICE_ROOT / "backups-after"))

    def test_b24_webhook_env_and_explicit_file(self) -> None:
        """Проверка загрузки вебхука Битрикс24 из ENV и через явный ENV_FILE."""
        # 1. Из B24_WEBHOOK_URL
        os.environ["B24_WEBHOOK_URL"] = "https://env-portal.bitrix24.ru/rest/1/test/"
        self.assertEqual(load_webhook(), "https://env-portal.bitrix24.ru/rest/1/test/")

        # 2. Из временного .env файла
        os.environ.pop("B24_WEBHOOK_URL", None)
        with tempfile.NamedTemporaryFile("w", encoding="utf-8", delete=False) as tf:
            tf.write("# comment\nB24_WEBHOOK_URL = https://file-portal.bitrix24.ru/rest/1/secret/\n")
            temp_env_path = tf.name

        try:
            # Через аргумент env_path
            self.assertEqual(load_webhook(temp_env_path), "https://file-portal.bitrix24.ru/rest/1/secret/")

            # Через переменную окружения ENV_FILE
            os.environ["ENV_FILE"] = temp_env_path
            self.assertEqual(load_webhook(), "https://file-portal.bitrix24.ru/rest/1/secret/")
        finally:
            if os.path.exists(temp_env_path):
                os.remove(temp_env_path)

    def test_ping_icmp_cross_platform_command_selection(self) -> None:
        """Проверка генерации корректных команд ping для Windows и Linux."""
        dummy_host = "11.100.24.18"

        # Симуляция Windows
        with patch("sys.platform", "win32"), patch("subprocess.run") as mock_run:
            mock_run.return_value = MagicMock(stdout="Reply from 11.100.24.18: bytes=32 time=5ms TTL=64")
            ok, ms = cameras.ping_icmp(dummy_host)
            self.assertTrue(ok)
            self.assertEqual(ms, 5.0)
            mock_run.assert_called_once_with(
                ["ping", "-n", "1", "-w", "1000", dummy_host], capture_output=True, text=True, timeout=5
            )

        # Симуляция Linux / Docker
        with patch("sys.platform", "linux"), patch("subprocess.run") as mock_run:
            mock_run.return_value = MagicMock(stdout="64 bytes from 11.100.24.18: icmp_seq=1 ttl=64 time=1.25 ms")
            ok, ms = cameras.ping_icmp(dummy_host)
            self.assertTrue(ok)
            self.assertEqual(ms, 1.25)
            mock_run.assert_called_once_with(
                ["ping", "-c", "1", "-W", "1", dummy_host], capture_output=True, text=True, timeout=5
            )

    def test_ping_icmp_output_parsing(self) -> None:
        """Проверка разбора различных форматов вывода ping."""
        # Windows: time<1ms
        with patch("subprocess.run") as mock_run:
            mock_run.return_value = MagicMock(stdout="Reply from 11.100.24.18: bytes=32 time<1ms TTL=64")
            ok, ms = cameras.ping_icmp("11.100.24.18")
            self.assertTrue(ok)
            self.assertEqual(ms, 0.5)

        # Linux: дробные миллисекунды (time=0.456 ms)
        with patch("subprocess.run") as mock_run:
            mock_run.return_value = MagicMock(stdout="64 bytes from 11.100.24.18: icmp_seq=1 ttl=63 time=0.456 ms")
            ok, ms = cameras.ping_icmp("11.100.24.18")
            self.assertTrue(ok)
            self.assertEqual(ms, 0.456)

        # Недоступный хост (нет TTL)
        with patch("subprocess.run") as mock_run:
            mock_run.return_value = MagicMock(stdout="Destination host unreachable.")
            ok, ms = cameras.ping_icmp("11.100.24.18")
            self.assertFalse(ok)
            self.assertIsNone(ms)

    def test_no_hardcoded_windows_drive_paths_in_codebase(self) -> None:
        """Проверка отсутствия захардкоженных абсолютных путей Windows в исходном коде."""
        base_dir = os.path.abspath(os.path.join(HERE, "..", "src", "parking"))
        subdirs = ["", "adapters", "api", "domain", "store", "tools"]

        for subdir in subdirs:
            dir_path = os.path.join(base_dir, subdir)
            if not os.path.isdir(dir_path):
                continue
            for fname in os.listdir(dir_path):
                if not fname.endswith(".py") or fname.startswith("test_"):
                    continue
                file_full = os.path.join(dir_path, fname)
                with open(file_full, encoding="utf-8", errors="replace") as f:
                    content = f.read()

                # Исключаем имитацию путей файлов браузера (например fakepath)
                lines = content.splitlines()
                for line_idx, line in enumerate(lines, 1):
                    # Проверяем жесткие пути C:\ и C:/
                    if "C:/" in line or "C:\\" in line:
                        if "fakepath" in line.lower():
                            continue
                        self.fail(
                            f"Найдена захардкоженная ссылка на Windows диск C: в {subdir}/{fname}:{line_idx}\nСтрока: {line}"
                        )

                    # Проверяем сетевые UNC-пути вида \\kipsan
                    if "\\\\kipsan" in line.lower():
                        self.fail(
                            f"Найден захардкоженный сетевой путь \\\\kipsan в {subdir}/{fname}:{line_idx}\nСтрока: {line}"
                        )

    def test_parking_dry_run_guard(self) -> None:
        """Проверка безопасного режима PARKING_DRY_RUN и блокировки перевода в боевой режим."""
        from parking.config import Settings
        from parking.service import ParkingService

        with tempfile.NamedTemporaryFile(suffix=".db") as tf:
            db_path = tf.name

        with patch.dict(os.environ, {"PARKING_DRY_RUN": "true"}):
            settings = Settings()
            self.assertTrue(settings.dry_run)
            svc = ParkingService(db_path, force_dry_run=True)
            self.assertEqual(svc.store.get_setting("autosync_dry_run", ""), "1")
            # Попытка выключить dry_run блокируется
            st = svc.autosync_set(dry_run=False)
            self.assertTrue(st["dry_run"])
            self.assertEqual(svc.store.get_setting("autosync_dry_run", ""), "1")


if __name__ == "__main__":
    unittest.main()
