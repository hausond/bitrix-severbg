# Bitrix-auto

Монорепозиторий сервисов автоматизации УК «Северный Берег». Включает интеграцию с Битрикс24, управление доступом к системе видеонаблюдения IPEYE и интеграцию парковок Redline.

## Архитектура и стандарты

- [Архитектура и план миграции](docs/architecture.md)
- [Инженерные стандарты](docs/engineering-standards.md)
- [Целевая архитектура](docs/TARGET_ARCHITECTURE.md)

## Сервисы

| Сервис | Язык | Назначение | Порт |
|---|---|---|---|
| `panel` | Python + JS | Веб-панель оператора (интерфейс, аудит, мониторинг) | 8080 |
| [`parking`](services/parking/README.md) | Python | Сервис парковок (воронка CRM, обработка номеров) | 8081 |
| [`video-access`](services/video-access/README.md) | Go | Обработка заявок на доступ к видеонаблюдению | 8082 |
| `bitrix-gateway` | Go | Единый шлюз к API Битрикс24 с ограничением частоты запросов | 8083 |
| `ipeye-gateway` | Go | Шлюз к API и личному кабинету IPEYE | 8084 |
| `redline-gateway` | Python | Шлюз к камерам распознавания номеров Redline | 8086 |
| `documents` | Python | Распознавание паспортов и документов (OCR) | 8010, 8011 |
| `KKT-Inventory` | PowerShell | Инвентаризация ККТ | — |

## Быстрый старт

Инструкции по запуску и эксплуатации сервисов:
- [Инструкция по запуску video-access](services/video-access/README.md)
- [Инструкция по запуску parking](services/parking/README.md)
