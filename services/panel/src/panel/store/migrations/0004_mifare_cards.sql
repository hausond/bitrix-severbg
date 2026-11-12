-- Метки Mifare панелей домофонов Beward (Настройки → Метки Mifare → Основные, 10.12d).
--
-- Назначение: резервное хранение прописанных ключей/карт, чтобы восстановить их
-- после сброса/замены панели (Import CSV).
--
-- Хранение — одна строка на панель; метки — JSON-массив, формат совпадает с CSV
-- экспорта панели (UID/Type/ProtectedMode/CipherIndex/Code/Sector/Apartment/
-- Owner/AutoPersonalize/Service/Index), чтобы Import шёл без преобразований.
CREATE TABLE IF NOT EXISTS mifare_cards (
    panel_id   TEXT PRIMARY KEY,          -- id панели (iw-<host>-без-точек>)
    site       TEXT,
    entrance   TEXT,
    host       TEXT,
    cards_json TEXT NOT NULL,             -- JSON: массив меток (секрет: UID/Cipher)
    count      INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL,
    updated_by TEXT,
    source     TEXT                       -- panel (прочитано с панели) | manual (импорт/правка)
);
CREATE INDEX IF NOT EXISTS mifare_cards_site ON mifare_cards(site);
