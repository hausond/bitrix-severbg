"""Реестр камер парковок: идентификаторы, паркинги, адреса камер в ЛВС (данные, без I/O).

Учётные данные — только в окружении: имена переменных в `user_env`/`pass_env`, общие —
`CAMERA_USER`/`CAMERA_PASSWORD` (adapters/cameras.camera_creds).
"""

from __future__ import annotations

# Камеры (из docs/11, docs/12). Логины/пароли — из окружения, если заданы.
CAMERAS: list[dict] = [
    {"id": "cam-mkr17-1", "name": "Строение 1 (мкр. 17)", "park": "51",
     "addr": "г. Нефтеюганск, мкр. 17, строение 1",
     "host": "11.100.24.18", "port": 80, "group": 1,
     "user_env": "CAMERA_11_100_24_18_USER", "pass_env": "CAMERA_11_100_24_18_PASSWORD"},
    {"id": "cam-soor2-1", "name": "Сооружение 2/1", "park": "53",
     "addr": "г. Нефтеюганск, сооружение 2/1",
     "host": "11.100.22.81", "port": 80, "group": 1,
     "user_env": "CAMERA_11_100_22_81_USER", "pass_env": "CAMERA_11_100_22_81_PASSWORD"},
    {"id": "cam-mkr17-11b", "name": "Строение 11б (мкр. 17)", "park": "55",
     "addr": "г. Нефтеюганск, мкр. 17, строение 11б",
     "host": "11.100.14.253", "port": 80, "group": 1,
     "user_env": "CAMERA_11_100_14_253_USER", "pass_env": "CAMERA_11_100_14_253_PASSWORD"},
]
