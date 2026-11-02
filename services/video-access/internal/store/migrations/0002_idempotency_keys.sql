-- Ключи идемпотентности API панели (POST /v1/cycles): ключ и сохранённый ответ живут не меньше 24 ч и
-- переживают перезапуск сервиса (стандарт §6.5). Тел запросов и ПДн здесь нет: ответ — время постановки цикла.
CREATE TABLE IF NOT EXISTS idempotency_keys (
	caller          TEXT    NOT NULL,
	idem_key        TEXT    NOT NULL,
	response_status INTEGER NOT NULL,
	response_body   BLOB    NOT NULL,
	created_at      TEXT    NOT NULL,
	expires_at      TEXT    NOT NULL,
	PRIMARY KEY (caller, idem_key)
);
CREATE INDEX IF NOT EXISTS idempotency_keys_expires ON idempotency_keys(expires_at);
