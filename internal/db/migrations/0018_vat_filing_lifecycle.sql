-- P0.7 manual filing, replacement returns and settlement.
--
-- A confirmed snapshot (0017) is a local confirmation: it freezes the figures
-- and locks the months, but it is no evidence that Vero received anything.
-- Every later step is its own append-only record, written in the transaction
-- that audits it:
--   * vat_return_corrections links a replacement revision to the revision it
--     replaces, with the reason and the per-field delta;
--   * vat_return_submissions holds the manual submission evidence of one
--     revision and, as a separate later step, Vero's acceptance evidence;
--   * vat_settlements holds each VAT payment or refund and its journal entry.
-- Revision numbers keep their 0017 meaning: revision 1 is the original (R0),
-- revision 2 the first replacement (R1), and so on. The newest revision of a
-- period is its active revision.

-- A nonzero transfer belongs to exactly one frozen revision. Do not write
-- into already locked periods on upgrade: a missing pre-0018 transfer is
-- reviewed and posted through controlled reopen and confirmation.
CREATE UNIQUE INDEX idx_vat_transfer_snapshot ON journal_entries(source_id)
    WHERE source_type = 'vat_transfer';

CREATE TABLE vat_return_corrections (
    snapshot_id INTEGER PRIMARY KEY REFERENCES vat_return_snapshots(id),
    previous_snapshot_id INTEGER NOT NULL UNIQUE REFERENCES vat_return_snapshots(id),
    period TEXT NOT NULL,
    reason TEXT NOT NULL CHECK(trim(reason) <> ''),
    -- Changed fields (previous, current, delta cents) and the events added
    -- since the previous revision. Empty only for imported revisions that
    -- were confirmed before this migration; their delta is computed on read
    -- from the two immutable snapshots.
    delta_json TEXT NOT NULL DEFAULT '',
    delta_payable_cents INTEGER NOT NULL,
    legacy INTEGER NOT NULL DEFAULT 0 CHECK(legacy IN (0, 1)),
    created_by INTEGER REFERENCES users(id),
    created_at TEXT NOT NULL,
    CHECK(snapshot_id <> previous_snapshot_id),
    CHECK(legacy = 1 OR delta_json <> '')
);

CREATE TRIGGER vat_return_corrections_linked
BEFORE INSERT ON vat_return_corrections
WHEN EXISTS (SELECT 1 FROM vat_return_corrections WHERE snapshot_id = NEW.snapshot_id OR previous_snapshot_id = NEW.previous_snapshot_id)
  OR NOT EXISTS (SELECT 1 FROM vat_return_snapshots s JOIN vat_return_snapshots p ON p.period = s.period AND p.revision = s.revision - 1
                 WHERE s.id = NEW.snapshot_id AND p.id = NEW.previous_snapshot_id AND s.period = NEW.period)
BEGIN
    SELECT RAISE(ABORT, 'a correction links one revision to the revision it replaces');
END;

CREATE TRIGGER vat_return_corrections_no_update
BEFORE UPDATE ON vat_return_corrections
BEGIN
    SELECT RAISE(ABORT, 'VAT return corrections are immutable');
END;

CREATE TRIGGER vat_return_corrections_no_delete
BEFORE DELETE ON vat_return_corrections
BEGIN
    SELECT RAISE(ABORT, 'VAT return corrections are immutable');
END;

-- Revisions confirmed again after a controlled reopen before this migration
-- become replacements. Their reason is the latest reopen reason in the audit
-- log before the revision was confirmed; none is invented.
INSERT INTO vat_return_corrections (snapshot_id, previous_snapshot_id, period, reason, delta_payable_cents, legacy, created_by, created_at)
SELECT s.id, p.id, s.period,
       COALESCE(NULLIF(trim((SELECT substr(a.detail, instr(a.detail, s.period || ' — ') + length(s.period || ' — '))
                             FROM audit_log a
                             WHERE a.action = 'vat_period_reopened' AND a.at <= s.confirmed_at
                               AND instr(a.detail, s.period || ' — ') > 0
                             ORDER BY a.at DESC, a.id DESC LIMIT 1)), ''),
                'revision confirmed before replacement tracking; reason not recorded'),
       s.net_payable_cents - p.net_payable_cents, 1, s.confirmed_by, s.confirmed_at
FROM vat_return_snapshots s
JOIN vat_return_snapshots p ON p.period = s.period AND p.revision = s.revision - 1
WHERE s.revision >= 2;

CREATE TABLE vat_return_submissions (
    id INTEGER PRIMARY KEY,
    snapshot_id INTEGER NOT NULL UNIQUE REFERENCES vat_return_snapshots(id),
    period TEXT NOT NULL,
    channel TEXT NOT NULL CHECK(channel IN ('omavero', 'file_upload', 'paper')),
    -- Retain the precision of the evidence: a date or a timestamp with offset.
    submitted_at TEXT NOT NULL CHECK(length(submitted_at) >= 10 AND date(submitted_at) IS NOT NULL),
    vero_reference TEXT NOT NULL DEFAULT '',
    receipt_voucher_id INTEGER REFERENCES vouchers(id),
    note TEXT NOT NULL DEFAULT '',
    submitted_by INTEGER REFERENCES users(id),
    recorded_at TEXT NOT NULL,
    accepted_on TEXT CHECK(accepted_on IS NULL OR length(accepted_on) = 10),
    acceptance_reference TEXT NOT NULL DEFAULT '',
    acceptance_voucher_id INTEGER REFERENCES vouchers(id),
    acceptance_note TEXT NOT NULL DEFAULT '',
    accepted_by INTEGER REFERENCES users(id),
    accepted_recorded_at TEXT,
    CHECK(trim(vero_reference) <> '' OR receipt_voucher_id IS NOT NULL),
    CHECK((accepted_on IS NULL) = (accepted_recorded_at IS NULL)),
    CHECK(accepted_on IS NULL OR trim(acceptance_reference) <> '' OR acceptance_voucher_id IS NOT NULL),
    CHECK(accepted_on IS NULL OR accepted_on >= substr(submitted_at, 1, 10))
);

CREATE INDEX idx_vat_return_submissions_period ON vat_return_submissions(period);

CREATE TRIGGER vat_return_submissions_insert
BEFORE INSERT ON vat_return_submissions
WHEN EXISTS (SELECT 1 FROM vat_return_submissions WHERE id = NEW.id OR snapshot_id = NEW.snapshot_id)
  OR NEW.snapshot_id IS NOT (SELECT id FROM vat_return_snapshots WHERE period = NEW.period ORDER BY revision DESC LIMIT 1)
  OR NEW.accepted_on IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'VAT submission evidence is recorded once per revision, before acceptance');
END;

-- Acceptance is the only later change, made once, with its own evidence.
CREATE TRIGGER vat_return_submissions_accept_once
BEFORE UPDATE ON vat_return_submissions
WHEN OLD.accepted_on IS NOT NULL
  OR NEW.accepted_on IS NULL
  OR NEW.id != OLD.id
  OR NEW.snapshot_id != OLD.snapshot_id
  OR NEW.period != OLD.period
  OR NEW.channel != OLD.channel
  OR NEW.submitted_at != OLD.submitted_at
  OR OLD.snapshot_id IS NOT (SELECT id FROM vat_return_snapshots WHERE period = OLD.period ORDER BY revision DESC LIMIT 1)
  OR NEW.vero_reference != OLD.vero_reference
  OR NEW.receipt_voucher_id IS NOT OLD.receipt_voucher_id
  OR NEW.note != OLD.note
  OR NEW.submitted_by IS NOT OLD.submitted_by
  OR NEW.recorded_at != OLD.recorded_at
BEGIN
    SELECT RAISE(ABORT, 'VAT submission evidence is immutable');
END;

CREATE TRIGGER vat_return_submissions_no_delete
BEFORE DELETE ON vat_return_submissions
BEGIN
    SELECT RAISE(ABORT, 'VAT submission evidence is immutable');
END;

-- Receipts are ordinary retained vouchers; their bytes and metadata are frozen.
CREATE TRIGGER vat_receipt_voucher_locked
BEFORE UPDATE ON vouchers
WHEN EXISTS (SELECT 1 FROM vat_return_submissions WHERE receipt_voucher_id = OLD.id OR acceptance_voucher_id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'VAT filing receipts are immutable');
END;

CREATE TRIGGER vat_receipt_voucher_retained
BEFORE DELETE ON vouchers
WHEN EXISTS (SELECT 1 FROM vat_return_submissions WHERE receipt_voucher_id = OLD.id OR acceptance_voucher_id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'VAT filing receipts are retained');
END;

CREATE TABLE vat_settlements (
    id INTEGER PRIMARY KEY,
    period TEXT NOT NULL,
    snapshot_id INTEGER NOT NULL REFERENCES vat_return_snapshots(id),
    kind TEXT NOT NULL CHECK(kind IN ('payment', 'refund')),
    date TEXT NOT NULL CHECK(length(date) = 10),
    amount_cents INTEGER NOT NULL CHECK(amount_cents > 0),
    bank_reference TEXT NOT NULL DEFAULT '',
    account_id INTEGER NOT NULL REFERENCES accounts(id),
    journal_entry_id INTEGER UNIQUE REFERENCES journal_entries(id),
    bank_transaction_id INTEGER REFERENCES bank_transactions(id),
    note TEXT NOT NULL DEFAULT '',
    created_by INTEGER REFERENCES users(id),
    created_at TEXT NOT NULL,
    reversed_at TEXT,
    reversed_by INTEGER REFERENCES users(id),
    reversal_entry_id INTEGER REFERENCES journal_entries(id),
    reversal_reason TEXT NOT NULL DEFAULT '',
    CHECK((reversed_at IS NULL) = (reversal_entry_id IS NULL)),
    CHECK(reversed_at IS NULL OR trim(reversal_reason) <> '')
);

CREATE INDEX idx_vat_settlements_period ON vat_settlements(period);
CREATE UNIQUE INDEX idx_vat_settlements_bank_active ON vat_settlements(bank_transaction_id)
    WHERE bank_transaction_id IS NOT NULL AND reversed_at IS NULL;

CREATE TRIGGER vat_settlements_insert
BEFORE INSERT ON vat_settlements
WHEN EXISTS (SELECT 1 FROM vat_settlements WHERE id = NEW.id)
  OR NEW.snapshot_id IS NOT (SELECT id FROM vat_return_snapshots WHERE period = NEW.period ORDER BY revision DESC LIMIT 1)
  OR NEW.reversed_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'a VAT settlement belongs to a confirmed revision of its period');
END;

-- The only changes are linking the posted entry once and reversing once.
CREATE TRIGGER vat_settlements_guarded_update
BEFORE UPDATE ON vat_settlements
WHEN NEW.id != OLD.id
  OR NEW.period != OLD.period
  OR NEW.snapshot_id != OLD.snapshot_id
  OR NEW.kind != OLD.kind
  OR NEW.date != OLD.date
  OR NEW.amount_cents != OLD.amount_cents
  OR NEW.bank_reference != OLD.bank_reference
  OR NEW.account_id != OLD.account_id
  OR NEW.bank_transaction_id IS NOT OLD.bank_transaction_id
  OR NEW.note != OLD.note
  OR NEW.created_by IS NOT OLD.created_by
  OR NEW.created_at != OLD.created_at
  OR NEW.journal_entry_id IS NULL
  OR (OLD.journal_entry_id IS NOT NULL AND NEW.journal_entry_id != OLD.journal_entry_id)
  OR OLD.reversed_at IS NOT NULL
  OR (OLD.journal_entry_id IS NULL AND NEW.reversed_at IS NOT NULL)
  OR (NEW.reversed_at IS NULL AND (NEW.reversed_by IS NOT OLD.reversed_by OR NEW.reversal_reason != OLD.reversal_reason))
BEGIN
    SELECT RAISE(ABORT, 'VAT settlements are immutable; reverse them instead');
END;

CREATE TRIGGER vat_settlements_no_delete
BEFORE DELETE ON vat_settlements
BEGIN
    SELECT RAISE(ABORT, 'VAT settlements are immutable; reverse them instead');
END;
