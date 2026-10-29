// Package config — настройки шлюза: переменные окружения BITRIX_GW_* (секрет —
// только URL вебхука; токены вызывающих — BITRIX_GW_TOKEN_<CALLER>, их читает
// bearer.FromEnv) и файл политик вызывающих (YAML, путь — BITRIX_GW_POLICY_FILE).
// Всё проверяется при старте; ошибка называет параметр, но не его значение.
package config
