-- P0.6 return engine: an immutable snapshot of each confirmed VAT return,
-- written in the same transaction as the filing locks and deadline. It keeps
-- the computed boxes, the tax-event set (by tax date) and both reconciliation
-- sides so a later replacement (P0.7) can be compared with what was confirmed.
-- A controlled reopen never edits a snapshot; confirming again adds a revision.
CREATE TABLE vat_return_snapshots (
    id INTEGER PRIMARY KEY,
    period TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK(revision >= 1),
    period_kind TEXT NOT NULL CHECK(period_kind IN ('monthly', 'quarterly', 'annual')),
    period_start TEXT NOT NULL,
    period_end TEXT NOT NULL,
    calc_start TEXT NOT NULL,
    calc_end TEXT NOT NULL,
    due_date TEXT NOT NULL,
    rule_version TEXT NOT NULL,
    input_digest TEXT NOT NULL CHECK(length(input_digest) = 64),
    is_nil INTEGER NOT NULL CHECK(is_nil IN (0, 1)),
    output_vat_cents INTEGER NOT NULL,
    deductible_vat_cents INTEGER NOT NULL,
    net_payable_cents INTEGER NOT NULL,
    ledger_output_cents INTEGER NOT NULL,
    ledger_input_cents INTEGER NOT NULL,
    event_count INTEGER NOT NULL,
    legacy_document_count INTEGER NOT NULL,
    boxes_json TEXT NOT NULL,
    events_json TEXT NOT NULL,
    reconciliation_json TEXT NOT NULL,
    confirmed_by INTEGER REFERENCES users(id),
    confirmed_at TEXT NOT NULL,
    UNIQUE(period, revision)
);

-- SQLite REPLACE can delete a conflicting row without firing DELETE triggers.
CREATE TRIGGER vat_return_snapshots_no_replace
BEFORE INSERT ON vat_return_snapshots
WHEN EXISTS (SELECT 1 FROM vat_return_snapshots
             WHERE id = NEW.id OR (period = NEW.period AND revision = NEW.revision))
BEGIN
    SELECT RAISE(ABORT, 'VAT return snapshots are immutable');
END;

CREATE TRIGGER vat_return_snapshots_no_update
BEFORE UPDATE ON vat_return_snapshots
BEGIN
    SELECT RAISE(ABORT, 'VAT return snapshots are immutable');
END;

CREATE TRIGGER vat_return_snapshots_no_delete
BEFORE DELETE ON vat_return_snapshots
BEGIN
    SELECT RAISE(ABORT, 'VAT return snapshots are immutable');
END;
