#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
test_structured_logging.py — тесты структурированного JSON-логирования, генерации UUIDv7 и маскирования ПДн.
(Шаг 7 миграции к целевой архитектуре, docs/engineering-standards.md §9, §10).
"""

from __future__ import annotations

import io
import json
import os
import sys
import tempfile
import time
import unittest
import uuid

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(HERE, "..", "scripts"))

from store import Store
from structured_logger import (
    generate_uuidv7,
    get_current_request_id,
    log_event,
    mask_pii_value,
    mask_text,
    set_current_request_id,
    StructuredLogger,
)


class TestStructuredLogging(unittest.TestCase):
    """Тестирование UUIDv7, PII фильтрации и JSON-структуры логов."""

    def test_uuidv7_generation(self) -> None:
        """Проверка генерации UUIDv7 по стандарту RFC 9562."""
        raw_uuid = generate_uuidv7()
        parsed = uuid.UUID(raw_uuid)

        self.assertEqual(parsed.version, 7, f"Ожидалась версия 7, получено {parsed.version}")
        self.assertEqual(parsed.variant, uuid.RFC_4122, "Ожидался вариант RFC 4122")
        self.assertEqual(len(raw_uuid), 36)

        # Проверка временной монотонности (первые 48 бит)
        id1 = generate_uuidv7()
        time.sleep(0.005)
        id2 = generate_uuidv7()
        ts1 = int(uuid.UUID(id1).int >> 80)
        ts2 = int(uuid.UUID(id2).int >> 80)
        self.assertLessEqual(ts1, ts2)

    def test_pii_masking_text(self) -> None:
        """Проверка фильтрации персональных данных и токенов в произвольном тексте."""
        text = (
            "Заявка на добавление госномера A000BC77 для владельца с телефоном +7 (900) 000-12-34 "
            "и email resident@example.com через вебхук https://b24.example.com/rest/1/token12/"
        )
        masked = mask_text(text)

        self.assertIn("A000**77", masked)
        self.assertNotIn("A000BC77", masked)
        self.assertIn("+7 900 *** ** 34", masked)
        self.assertNotIn("000-12-34", masked)
        self.assertIn("r***@example.com", masked)
        self.assertNotIn("resident@example.com", masked)
        self.assertIn("/rest/1/***/", masked)
        self.assertNotIn("token12", masked)

    def test_pii_masking_nested_data(self) -> None:
        """Проверка рекурсивного маскирования структур данных."""
        data = {
            "password": "example_super_password",
            "token": "example_secret_token",
            "phone": "+7 900 000-43-21",
            "plate": "B000OP77",
            "details": {
                "owner": "Сидоров С.С.",
                "comment": "Звонить по номеру +7 (900) 000-22-33",
            },
        }
        masked = mask_pii_value(data)

        self.assertEqual(masked["password"], "***")
        self.assertEqual(masked["token"], "***")
        self.assertIn("+7 900 *** ** 21", masked["phone"])
        self.assertIn("B000**77", masked["plate"])
        self.assertIn("+7 900 *** ** 33", masked["details"]["comment"])

    def test_log_event_json_structure(self) -> None:
        """Проверка обязательных полей JSON-лога (docs/engineering-standards.md §10.1)."""
        stream = io.StringIO()
        req_id = generate_uuidv7()
        set_current_request_id(req_id)

        entry = log_event(
            level="INFO",
            msg="Тестовое событие с номером P000OH186",
            subsystem="sync",
            stream=stream,
            deal_id=8671,
            camera_id="24.18",
        )

        output_line = stream.getvalue().strip()
        parsed = json.loads(output_line)

        self.assertEqual(parsed["level"], "INFO")
        self.assertEqual(parsed["service"], "parking")
        self.assertEqual(parsed["version"], "1.0.0")
        self.assertEqual(parsed["subsystem"], "sync")
        self.assertEqual(parsed["request_id"], req_id)
        self.assertEqual(parsed["deal_id"], 8671)
        self.assertEqual(parsed["camera_id"], "24.18")
        self.assertIn("P000**186", parsed["msg"])
        self.assertNotIn("P000OH186", parsed["msg"])

    def test_store_log_integration(self) -> None:
        """Проверка интеграции Store.log с выводом JSON и сохранением в SQLite."""
        fd, db_path = tempfile.mkstemp(suffix=".db")
        os.close(fd)
        try:
            store = Store(db_path)
            stream = io.StringIO()

            # Тестируем логирование через Store.log
            test_req_id = generate_uuidv7()
            set_current_request_id(test_req_id)

            store.log(
                level="warn",
                source="sync",
                message="Номер M000MM77 уже существует на камере 24.18",
            )

            # Проверяем, что в SQLite попала очищенная от ПДн запись
            rows = store.list_log(limit=5)
            self.assertEqual(len(rows), 1)
            saved_msg = rows[0]["message"]
            self.assertIn("M000**77", saved_msg)
            self.assertNotIn("M000MM77", saved_msg)

            store.close()
        finally:
            if os.path.exists(db_path):
                try:
                    os.remove(db_path)
                except OSError:
                    pass

    def test_structured_logger_helper(self) -> None:
        """Проверка удобного хелпера StructuredLogger."""
        logger = StructuredLogger("cameras")
        stream = io.StringIO()

        entry = log_event(
            level="ERROR",
            msg="Ошибка подключения к камере 11.100.24.18: Connection refused",
            subsystem=logger.subsystem,
            stream=stream,
        )

        self.assertEqual(entry["level"], "ERROR")
        self.assertEqual(entry["subsystem"], "cameras")
        self.assertIn("Connection refused", entry["msg"])


if __name__ == "__main__":
    unittest.main()
