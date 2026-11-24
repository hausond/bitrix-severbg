CREATE TABLE accounts (
    id INTEGER PRIMARY KEY,
    provider TEXT NOT NULL CHECK (provider IN ('ipeye', 'bitrix24', 'regru', 'mango_office', 'uis')),
    external_id TEXT NOT NULL CHECK (length(trim(external_id)) > 0),
    name TEXT NOT NULL CHECK (length(trim(name)) > 0),
    source TEXT NOT NULL CHECK (length(trim(source)) > 0),
    observed_at TEXT NOT NULL,
    UNIQUE (provider, external_id)
) STRICT;

CREATE TABLE balances (
    account_id INTEGER PRIMARY KEY REFERENCES accounts(id),
    amount_minor INTEGER,
    currency TEXT,
    source TEXT NOT NULL CHECK (length(trim(source)) > 0),
    observed_at TEXT NOT NULL,
    CHECK ((amount_minor IS NULL) = (currency IS NULL)),
    CHECK (currency GLOB '[A-Z][A-Z][A-Z]')
) STRICT;

CREATE TABLE terms (
    account_id INTEGER PRIMARY KEY REFERENCES accounts(id),
    paid_through_date TEXT,
    next_charge_date TEXT,
    source TEXT NOT NULL CHECK (length(trim(source)) > 0),
    observed_at TEXT NOT NULL
) STRICT;

CREATE TABLE invoices (
    id INTEGER PRIMARY KEY,
    account_id INTEGER NOT NULL REFERENCES accounts(id),
    external_id TEXT NOT NULL CHECK (length(trim(external_id)) > 0),
    amount_minor INTEGER CHECK (amount_minor >= 0),
    currency TEXT,
    issued_on TEXT,
    due_on TEXT,
    source TEXT NOT NULL CHECK (length(trim(source)) > 0),
    observed_at TEXT NOT NULL,
    UNIQUE (account_id, external_id),
    CHECK ((amount_minor IS NULL) = (currency IS NULL)),
    CHECK (currency GLOB '[A-Z][A-Z][A-Z]'),
    CHECK (due_on >= issued_on)
) STRICT;

CREATE TABLE operations (
    id INTEGER PRIMARY KEY,
    account_id INTEGER NOT NULL REFERENCES accounts(id),
    external_id TEXT NOT NULL CHECK (length(trim(external_id)) > 0),
    amount_minor INTEGER,
    currency TEXT,
    occurred_at TEXT,
    source TEXT NOT NULL CHECK (length(trim(source)) > 0),
    observed_at TEXT NOT NULL,
    UNIQUE (account_id, external_id),
    CHECK ((amount_minor IS NULL) = (currency IS NULL)),
    CHECK (currency GLOB '[A-Z][A-Z][A-Z]')
) STRICT;
