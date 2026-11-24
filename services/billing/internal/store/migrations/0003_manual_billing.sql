ALTER TABLE invoices ADD COLUMN number TEXT;
ALTER TABLE invoices ADD COLUMN status TEXT CHECK (status IN ('draft', 'issued', 'paid', 'cancelled'));

ALTER TABLE operations ADD COLUMN kind TEXT CHECK (kind IN ('payment', 'top_up', 'charge', 'refund'));
ALTER TABLE operations ADD COLUMN invoice_id INTEGER REFERENCES invoices(id);

CREATE TABLE subscriptions (
  id INTEGER PRIMARY KEY,
  account_id INTEGER NOT NULL REFERENCES accounts(id),
  name TEXT NOT NULL CHECK (length(trim(name)) > 0),
  paid_through_date TEXT NOT NULL,
  next_charge_date TEXT,
  source TEXT NOT NULL CHECK (source = 'manual'),
  observed_at TEXT NOT NULL
) STRICT;

CREATE TABLE manual_creates (
  caller TEXT NOT NULL,
  key_hash BLOB NOT NULL,
  request_hash BLOB NOT NULL,
  result_json TEXT NOT NULL,
  PRIMARY KEY (caller, key_hash)
) STRICT;
