-- Шаг 10.19b/c: запись на роутеры MikroTik и доступ сервиса по ключу.
--
-- routers.read_only: запись на роутер запрещена (по умолчанию 1: ничего не меняется, пока администратор не снимет
-- флаг у конкретного роутера). Вторая защита — PC_ADMIN_ROUTER_WRITE_MODE=all только на эталоне и боевом сервере.
ALTER TABLE routers ADD COLUMN read_only INTEGER NOT NULL DEFAULT 1 CHECK (read_only IN (0, 1));

-- router_access: доступ сервиса к роутеру по ключу (отдельный пользователь pcadmin с минимальными правами).
-- Закрытый ключ здесь не хранится — он лежит в каталоге PC_ADMIN_ROUTER_KEY_DIR шифрованным (secretbox). Строка
-- появляется только после того, как вход по ключу проверен новым подключением.
-- restrict_state: none | pending (адрес SSH ограничен, таймер отката ещё идёт) | confirmed.
-- restrict_until: срок, до которого роутер сам вернёт прежний адрес SSH, если ограничение не подтверждено.
CREATE TABLE router_access (
    router_id     TEXT PRIMARY KEY REFERENCES routers (id) ON DELETE CASCADE,
    username      TEXT NOT NULL,
    key_type      TEXT NOT NULL CHECK (key_type IN ('ed25519', 'rsa')),
    fingerprint   TEXT NOT NULL,
    installed_at  TEXT NOT NULL,
    restrict_state TEXT NOT NULL DEFAULT 'none' CHECK (restrict_state IN ('none', 'pending', 'confirmed')),
    restrict_until TEXT
) WITHOUT ROWID;
