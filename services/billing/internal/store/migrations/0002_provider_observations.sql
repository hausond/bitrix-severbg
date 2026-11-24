ALTER TABLE balances ADD COLUMN effective_at TEXT;

CREATE TABLE service_snapshots (
  account_id INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
  observed_at TEXT NOT NULL
) STRICT;

CREATE TABLE services (
  id INTEGER PRIMARY KEY,
  account_id INTEGER NOT NULL REFERENCES service_snapshots(account_id) ON DELETE CASCADE,
  service_id TEXT NOT NULL CHECK (service_id <> ''),
  service_type TEXT NOT NULL CHECK (service_type <> ''),
  domain_name TEXT,
  expiration_date TEXT,
  source TEXT NOT NULL CHECK (source <> ''),
  observed_at TEXT NOT NULL,
  UNIQUE (account_id, service_id)
) STRICT;
