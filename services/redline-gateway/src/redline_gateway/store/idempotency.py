"""Хранилище ключей идемпотентности в SQLite (§6.5 стандарта)."""

from __future__ import annotations

import sqlite3
import time
from dataclasses import dataclass
from pathlib import Path


@dataclass(frozen=True, slots=True)
class IdempotencyRecord:
    key: str
    caller: str
    method: str
    path: str
    params_hash: str
    response_status: int
    response_body: str
    created_at: float


class IdempotencyStore:
    """Потокобезопасное хранилище результатов мутирующих операций в SQLite."""

    def __init__(self, db_path: Path) -> None:
        self.db_path = db_path
        self._ensure_dir()
        self.init_db()

    def _ensure_dir(self) -> None:
        self.db_path.parent.mkdir(parents=True, exist_ok=True)

    def _connect(self) -> sqlite3.Connection:
        conn = sqlite3.connect(str(self.db_path), timeout=5.0)
        conn.execute("PRAGMA journal_mode=WAL;")
        conn.execute("PRAGMA busy_timeout=5000;")
        conn.execute("PRAGMA foreign_keys=ON;")
        return conn

    def init_db(self) -> None:
        """Создает таблицы и индексы при старте."""
        with self._connect() as conn:
            conn.execute(
                """
                CREATE TABLE IF NOT EXISTS idempotency_keys (
                    key TEXT PRIMARY KEY,
                    caller TEXT NOT NULL,
                    method TEXT NOT NULL,
                    path TEXT NOT NULL,
                    params_hash TEXT NOT NULL,
                    response_status INTEGER NOT NULL,
                    response_body TEXT NOT NULL,
                    created_at REAL NOT NULL
                );
                """
            )
            conn.execute(
                """
                CREATE INDEX IF NOT EXISTS idx_idempotency_created_at
                ON idempotency_keys (created_at);
                """
            )
            conn.commit()

    def get_key(self, key: str) -> IdempotencyRecord | None:
        """Возвращает сохраненный результат по ключу идемпотентности."""
        with self._connect() as conn:
            cur = conn.cursor()
            cur.execute(
                """
                SELECT key, caller, method, path, params_hash,
                       response_status, response_body, created_at
                FROM idempotency_keys
                WHERE key = ?;
                """,
                (key,),
            )
            row = cur.fetchone()
            if not row:
                return None
            return IdempotencyRecord(
                key=row[0],
                caller=row[1],
                method=row[2],
                path=row[3],
                params_hash=row[4],
                response_status=row[5],
                response_body=row[6],
                created_at=row[7],
            )

    def save_key(
        self,
        key: str,
        caller: str,
        method: str,
        path: str,
        params_hash: str,
        response_status: int,
        response_body: str,
    ) -> None:
        """Сохраняет результат операции с ключом идемпотентности."""
        now = time.time()
        with self._connect() as conn:
            conn.execute(
                """
                INSERT OR REPLACE INTO idempotency_keys
                (key, caller, method, path, params_hash, response_status, response_body, created_at)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?);
                """,
                (key, caller, method, path, params_hash, response_status, response_body, now),
            )
            conn.commit()

    def cleanup_old_keys(self, max_age_seconds: int = 86400) -> int:
        """Удаляет ключи старше max_age_seconds (по умолчанию 24 ч)."""
        cutoff = time.time() - max_age_seconds
        with self._connect() as conn:
            cur = conn.execute(
                "DELETE FROM idempotency_keys WHERE created_at < ?;",
                (cutoff,),
            )
            conn.commit()
            return cur.rowcount
