#!/usr/bin/env python3
"""
test_domain.py — Юнит-тесты для чистой доменной логики (domain.py).

Запуск:
    uv run pytest tests/test_domain.py
"""

import datetime
import os
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))

from parking.domain import rules as domain


class TestDomainLogic(unittest.TestCase):
    def test_normalize_plate(self):
        # Кириллица -> Латиница, верхний регистр, без пробелов
        self.assertEqual(domain.normalize_plate("р000он186"), "P000OH186")
        self.assertEqual(domain.normalize_plate(" А 000 РС 186 "), "A000PC186")
        self.assertEqual(domain.normalize_plate("е000св186"), "E000CB186")
        self.assertEqual(domain.normalize_plate(""), "")
        self.assertEqual(domain.normalize_plate(None), "")

    def test_valid_plate(self):
        # Валидные госномера
        self.assertTrue(domain.valid_plate("P000OH186"))
        self.assertTrue(domain.valid_plate("A000PC186"))
        self.assertTrue(domain.valid_plate("A000B77"))
        self.assertTrue(domain.valid_plate("6390"))  # цифровой ID при удалении

        # Невалидные: слова-примечания (3+ букв подряд)
        self.assertFalse(domain.valid_plate("MECTO"))
        self.assertFalse(domain.valid_plate("MECTO70"))
        self.assertFalse(domain.valid_plate("HELLO"))
        self.assertFalse(domain.valid_plate(""))

    def test_field_list(self):
        deal = {
            "str_field": " P000OH186 ",
            "list_field": [" A000AA11 ", "", " B000BB22 "],
            "empty_list": [],
            "none_field": None,
        }
        self.assertEqual(domain.field_list(deal, "str_field"), ["P000OH186"])
        self.assertEqual(domain.field_list(deal, "list_field"), ["A000AA11", "B000BB22"])
        self.assertEqual(domain.field_list(deal, "empty_list"), [])
        self.assertEqual(domain.field_list(deal, "none_field"), [])
        self.assertEqual(domain.field_list(deal, "non_existent"), [])

    def test_split_plates(self):
        # 1. Через запятую
        p, j = domain.split_plates(["Р000ОН186,  А000РС186"])
        self.assertEqual(p, ["P000OH186", "A000PC186"])
        self.assertEqual(j, [])

        # 2. Через пробел
        p, j = domain.split_plates(["Р000ОН186 А000РС186"])
        self.assertEqual(p, ["P000OH186", "A000PC186"])
        self.assertEqual(j, [])

        # 3. Три номера без пробелов
        p, j = domain.split_plates(["Р000ОН186,А000РС186,Е000СВ186"])
        self.assertEqual(p, ["P000OH186", "A000PC186", "E000CB186"])

        # 4. Склеенные без разделителя
        p, j = domain.split_plates(["X000PC43E000YA186"])
        self.assertEqual(p, ["X000PC43", "E000YA186"])

        # 5. Номер с примечанием в скобках
        p, j = domain.split_plates(["Р000ОН186 (перезвоните)"])
        self.assertEqual(p, ["P000OH186"])
        self.assertEqual(j, ["Р000ОН186 (перезвоните)"])

        # 6. Только текст-примечание (без номеров)
        p, j = domain.split_plates(["Перезвоните мне 17-2/1, место 70"])
        self.assertEqual(p, [])
        self.assertEqual(j, ["Перезвоните мне 17-2/1, место 70"])

        # 7. Дублирование номеров (должно отсекаться с сохранением порядка)
        p, j = domain.split_plates(["P000OH186", "P000OH186", "A000PC186"])
        self.assertEqual(p, ["P000OH186", "A000PC186"])

    def test_park_name_and_camera(self):
        self.assertIn("мкр. 17, строение 1", domain.park_name("51"))
        self.assertIn("сооружение 2/1", domain.park_name("53"))
        self.assertIn("строение 11б", domain.park_name("55"))
        self.assertEqual(domain.park_name("999"), "паркинг 999")
        self.assertEqual(domain.park_name(""), "—")

        fake_cams = [
            {"id": "cam-mkr17-1", "name": "Камера 1"},
            {"id": "cam-soor2-1", "name": "Камера 2"},
        ]
        c1 = domain.parking_by_address("51", cameras=fake_cams)
        self.assertIsNotNone(c1)
        self.assertEqual(c1["id"], "cam-mkr17-1")

        c_unknown = domain.parking_by_address("999", cameras=fake_cams)
        self.assertIsNone(c_unknown)

    def test_status_for_stage(self):
        self.assertEqual(domain.status_for_stage(domain.NEW_STAGE), "new")
        self.assertEqual(domain.status_for_stage(domain.WON_STAGE), "done")
        self.assertEqual(domain.status_for_stage("C1:LOSE"), "error")
        self.assertEqual(domain.status_for_stage("C1:UC_Z3EIMF"), "error")
        self.assertEqual(domain.status_for_stage("C1:UC_RDQTJD"), "review")
        self.assertEqual(domain.status_for_stage("C1:UC_KA4QAU"), "review")
        self.assertEqual(domain.status_for_stage("C1:EXECUTING"), "processing")

    def test_ops_for_deal(self):
        # 1. Только добавление
        ops = domain.ops_for_deal(["A000AA11", "B000BB22"], [])
        self.assertEqual(ops, [("add", "A000AA11", ""), ("add", "B000BB22", "")])

        # 2. Только удаление
        ops = domain.ops_for_deal([], ["C000CC33"])
        self.assertEqual(ops, [("remove", "C000CC33", "")])

        # 3. Смена 1 на 1
        ops = domain.ops_for_deal(["B000BB22"], ["A000AA11"])
        self.assertEqual(ops, [("change", "A000AA11", "B000BB22")])

        # 4. Смена с неравным количеством (1 старый, 2 новых)
        ops = domain.ops_for_deal(["B000BB22", "C000CC33"], ["A000AA11"])
        self.assertEqual(
            ops,
            [
                ("change", "A000AA11", "B000BB22"),
                ("add", "C000CC33", ""),
            ],
        )

        # 5. Смена (2 старых, 1 новый)
        ops = domain.ops_for_deal(["C000CC33"], ["A000AA11", "B000BB22"])
        self.assertEqual(
            ops,
            [
                ("change", "A000AA11", "C000CC33"),
                ("remove", "B000BB22", ""),
            ],
        )

    def test_parse_created_at(self):
        # ISO со смещением (формат портала): время трактуется в своём поясе
        tz3 = datetime.timezone(datetime.timedelta(hours=3))
        self.assertEqual(
            domain.parse_created_at("2026-10-27T06:58:59+03:00"),
            int(datetime.datetime(2026, 10, 27, 6, 58, 59, tzinfo=tz3).timestamp()),
        )
        # Без смещения — считаем UTC
        self.assertEqual(
            domain.parse_created_at("2026-10-27T06:58:59"),
            int(datetime.datetime(2026, 10, 27, 6, 58, 59, tzinfo=datetime.UTC).timestamp()),
        )
        # unixtime (число) и пустое/неизвестное
        self.assertEqual(domain.parse_created_at(1750000000), 1750000000)
        self.assertEqual(domain.parse_created_at(None), 0)
        self.assertEqual(domain.parse_created_at(""), 0)
        self.assertEqual(domain.parse_created_at("не дата"), 0)

    def test_parse_deal(self):
        raw_deal = {
            "id": 1234,
            "stageId": "C1:NEW",
            "categoryId": 1,
            domain.F["add"]: ["Р000ОН186", "А000РС186"],
            domain.F["remove"]: [],
            domain.F["place"]: "42",
            domain.F["park"]: "51",
            "contactId": 555,
            "title": "Заявка на добавление",
        }
        res = domain.parse_deal(raw_deal)
        self.assertEqual(res["deal_id"], 1234)
        self.assertEqual(res["op"], "add")
        self.assertEqual(res["adds"], ["P000OH186", "A000PC186"])
        self.assertEqual(res["dels"], [])
        self.assertEqual(res["place"], "42")
        self.assertEqual(res["park_id"], "51")
        self.assertEqual(res["camera_id"], "cam-mkr17-1")
        self.assertEqual(res["contact_id"], 555)
        self.assertEqual(res["plate"], "P000OH186, A000PC186")
        self.assertEqual(res["new_plate"], "")

        # Заявка без номеров (только примечание)
        raw_junk = {
            "id": 1235,
            "stageId": "C1:NEW",
            domain.F["add"]: ["Позвоните владельцу"],
            domain.F["remove"]: [],
            domain.F["place"]: "10",
            domain.F["park"]: "53",
        }
        res_j = domain.parse_deal(raw_junk)
        self.assertEqual(res_j["op"], "unknown")
        self.assertEqual(res_j["adds"], [])
        self.assertEqual(res_j["junk"], ["Позвоните владельцу"])

    def test_can_move_to_won(self):
        # Разрешено из C1:NEW, если ещё не переводили
        ok, reason = domain.can_move_to_won(domain.NEW_STAGE, moved_won=False)
        self.assertTrue(ok)
        self.assertEqual(reason, "ok")

        # Запрещено, если уже переводили (защита от повторного письма)
        ok, reason = domain.can_move_to_won(domain.NEW_STAGE, moved_won=True)
        self.assertFalse(ok)
        self.assertEqual(reason, "already_moved")

        # Запрещено, если стадия уже изменилась
        ok, reason = domain.can_move_to_won(domain.WON_STAGE, moved_won=False)
        self.assertFalse(ok)
        self.assertEqual(reason, f"stage_is_{domain.WON_STAGE}")

    def test_mask_pii(self):
        # Маскирование номера
        self.assertEqual(domain.mask_pii("P000OH186", "plate"), "P000**186")
        self.assertEqual(domain.mask_pii("A000AA77", "plate"), "A000**77")

        # Маскирование телефона
        self.assertEqual(domain.mask_pii("+79000001234", "phone"), "+79000 *** ** 34")

        # Маскирование ФИО
        self.assertEqual(domain.mask_pii("Иванов Иван Иванович", "fio"), "Иванов И. И.")


if __name__ == "__main__":
    unittest.main()
