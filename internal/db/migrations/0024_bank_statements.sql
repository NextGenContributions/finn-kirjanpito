CREATE TABLE bank_csv_profiles (
    iban TEXT NOT NULL,
    name TEXT NOT NULL,
    format TEXT NOT NULL,
    saved_by INTEGER REFERENCES users(id),
    saved_at TEXT NOT NULL,
    PRIMARY KEY (iban, name)
);

ALTER TABLE bank_imports ADD COLUMN file_path TEXT;
ALTER TABLE bank_imports ADD COLUMN sha256 TEXT;
ALTER TABLE bank_imports ADD COLUMN size_bytes INTEGER;
ALTER TABLE bank_imports ADD COLUMN iban TEXT NOT NULL DEFAULT '';
ALTER TABLE bank_imports ADD COLUMN period_start TEXT NOT NULL DEFAULT '';
ALTER TABLE bank_imports ADD COLUMN period_end TEXT NOT NULL DEFAULT '';
ALTER TABLE bank_imports ADD COLUMN opening_cents INTEGER;
ALTER TABLE bank_imports ADD COLUMN movement_cents INTEGER;
ALTER TABLE bank_imports ADD COLUMN source_difference_cents INTEGER;
ALTER TABLE bank_imports ADD COLUMN csv_format TEXT;
ALTER TABLE bank_imports ADD COLUMN skipped_rows TEXT NOT NULL DEFAULT '[]';
ALTER TABLE bank_imports ADD COLUMN deleted_at TEXT;
ALTER TABLE bank_imports ADD COLUMN deleted_by INTEGER REFERENCES users(id);
ALTER TABLE bank_imports ADD COLUMN deletion_reason TEXT;
ALTER TABLE bank_imports ADD COLUMN explained_at TEXT;
ALTER TABLE bank_imports ADD COLUMN explained_by INTEGER REFERENCES users(id);
ALTER TABLE bank_imports ADD COLUMN explanation TEXT;
ALTER TABLE bank_imports ADD COLUMN explained_ledger_cents INTEGER;

CREATE UNIQUE INDEX bank_imports_source_hash ON bank_imports(sha256) WHERE sha256 IS NOT NULL;
CREATE INDEX bank_imports_active_period ON bank_imports(iban, period_start, period_end) WHERE deleted_at IS NULL;

ALTER TABLE bank_transactions ADD COLUMN source_line INTEGER;
ALTER TABLE bank_transactions ADD COLUMN counterparty TEXT NOT NULL DEFAULT '';
ALTER TABLE bank_transactions ADD COLUMN message TEXT NOT NULL DEFAULT '';
ALTER TABLE bank_transactions ADD COLUMN archived_reference TEXT NOT NULL DEFAULT '';
ALTER TABLE bank_transactions ADD COLUMN deleted_at TEXT;
CREATE UNIQUE INDEX bank_transactions_source_line ON bank_transactions(import_id, source_line) WHERE source_line IS NOT NULL;
