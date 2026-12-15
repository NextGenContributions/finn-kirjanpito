-- Round 3a: allow 'ignored' bank transactions, add year_locks and year_closings

CREATE TABLE bank_transactions_new (
    id INTEGER PRIMARY KEY,
    import_id INTEGER REFERENCES bank_imports(id),
    date TEXT NOT NULL,
    amount_cents INTEGER NOT NULL,
    description TEXT NOT NULL,
    reference TEXT NOT NULL DEFAULT '',
    matched_type TEXT NOT NULL DEFAULT '' CHECK(matched_type IN ('', 'sales_invoice', 'purchase_invoice', 'journal_entry', 'ignored')),
    matched_id INTEGER,
    journal_entry_id INTEGER REFERENCES journal_entries(id),
    imported_at TEXT NOT NULL
);

INSERT INTO bank_transactions_new (
    id, import_id, date, amount_cents, description, reference, matched_type, matched_id, journal_entry_id, imported_at
)
SELECT
    id, import_id, date, amount_cents, description, reference, matched_type, matched_id, journal_entry_id, imported_at
FROM bank_transactions;

DROP TABLE bank_transactions;
ALTER TABLE bank_transactions_new RENAME TO bank_transactions;
CREATE INDEX idx_bank_transactions_matched_date ON bank_transactions(matched_type, date);

CREATE TABLE IF NOT EXISTS year_locks (
    year INTEGER PRIMARY KEY,
    locked_at TEXT NOT NULL,
    locked_by INTEGER REFERENCES users(id)
);

CREATE TABLE IF NOT EXISTS year_closings (
    year INTEGER PRIMARY KEY,
    journal_entry_id INTEGER NOT NULL REFERENCES journal_entries(id),
    closed_at TEXT NOT NULL,
    closed_by INTEGER REFERENCES users(id)
);
