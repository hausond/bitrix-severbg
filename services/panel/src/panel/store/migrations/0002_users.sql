-- Учётные записи пользователей панели, зарегистрированные самостоятельно (10.12b).
-- Встроенные admin, operator и pc_admin остаются в окружении и в эту таблицу не попадают.
--
-- full_name — ПДн: его видит только встроенный администратор (список учётных записей); в логи, аудит и
-- метрики он не попадает. full_name_key — ФИО без регистра и лишних пробелов: уникальность по нему
-- (lower() в SQLite не работает с кириллицей, поэтому ключ считает код).
-- login хранится в нижнем регистре. role: NULL — ожидает назначения (доступа нет).
-- created_at — unix-время в секундах, как в остальных таблицах панели.
CREATE TABLE IF NOT EXISTS users (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    full_name     TEXT NOT NULL,
    full_name_key TEXT NOT NULL,
    login         TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    role          TEXT CHECK (role IS NULL OR role IN ('admin', 'operator', 'pc_admin')),
    disabled      INTEGER NOT NULL DEFAULT 0 CHECK (disabled IN (0, 1)),
    created_at    INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS users_login ON users(login);
CREATE UNIQUE INDEX IF NOT EXISTS users_full_name_key ON users(full_name_key);
CREATE INDEX IF NOT EXISTS users_role ON users(role);

-- Сессии пользователя удаляются по логину при смене роли, отключении и удалении.
CREATE INDEX IF NOT EXISTS sessions_user ON sessions(user_login);
