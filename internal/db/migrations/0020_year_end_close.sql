-- P0.9 close and statutory handoff gates.
--
-- Sealing a financial year now requires a readiness checklist computed from
-- the books. Where the law leaves a matter to the preparer's judgement (bank
-- items explained outside the app, evidence kept on paper, a reviewed
-- accrual or tax workpaper, comparatives from statements prepared elsewhere,
-- a VAT return confirmed after the close) the preparer records an explicit
-- attestation: actor, reason, timestamp and the facts it covers. Each seal
-- freezes one statement version: the statements, comparatives, notes, sign-off
-- and their hashes. Changing a sealed version is impossible; the controlled
-- reopen supersedes it and the next seal creates the next version.
-- Corporate income tax (6B) and Trade Register (PRH) handoffs are separate,
-- append-only evidence records; printing or exporting never creates one.

CREATE TABLE year_end_attestations (
    id INTEGER PRIMARY KEY,
    year INTEGER NOT NULL,
    gate TEXT NOT NULL CHECK(gate IN ('vat', 'bank', 'purchase_evidence', 'fixed_assets', 'accruals', 'tax', 'comparatives')),
    reason TEXT NOT NULL CHECK(trim(reason) <> ''),
    -- The facts the attestation covers. When the books change the facts
    -- differ, and the attestation no longer passes the gate.
    basis TEXT NOT NULL,
    attested_by INTEGER NOT NULL REFERENCES users(id),
    attested_at TEXT NOT NULL,
    revoked_at TEXT,
    revoked_by INTEGER REFERENCES users(id),
    revoke_reason TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX idx_year_end_attestations_active ON year_end_attestations(year, gate) WHERE revoked_at IS NULL;

CREATE TRIGGER year_end_attestations_no_delete BEFORE DELETE ON year_end_attestations
BEGIN
    SELECT RAISE(ABORT, 'year-end attestations are append-only');
END;

CREATE TRIGGER year_end_attestations_revoke_only BEFORE UPDATE ON year_end_attestations
WHEN OLD.revoked_at IS NOT NULL
  OR NEW.revoked_at IS NULL
  OR trim(NEW.revoke_reason) = ''
  OR NEW.id != OLD.id OR NEW.year != OLD.year OR NEW.gate != OLD.gate
  OR NEW.reason != OLD.reason OR NEW.basis != OLD.basis
  OR NEW.attested_by != OLD.attested_by OR NEW.attested_at != OLD.attested_at
BEGIN
    SELECT RAISE(ABORT, 'an attestation can only be withdrawn once, with a reason');
END;

CREATE TRIGGER year_end_attestations_open_year BEFORE INSERT ON year_end_attestations
WHEN EXISTS (SELECT 1 FROM fiscal_year_seals WHERE year = NEW.year AND reopened_at IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'the financial year is sealed');
END;

CREATE TABLE statement_versions (
    id INTEGER PRIMARY KEY,
    year INTEGER NOT NULL,
    version INTEGER NOT NULL CHECK(version >= 1),
    seal_id INTEGER NOT NULL UNIQUE REFERENCES fiscal_year_seals(id),
    start_date TEXT NOT NULL,
    end_date TEXT NOT NULL,
    -- SHA-256 hex digests. ledger_digest covers every posting up to the year
    -- end; statements_hash the income statement and balance sheet;
    -- comparatives_hash the prior-year figures; notes_hash the notes;
    -- review_digest the whole reviewed pack (what the preparer confirmed);
    -- signoff_hash the sign-off; pack_hash the stored pack_json.
    ledger_digest TEXT NOT NULL,
    statements_hash TEXT NOT NULL,
    comparatives_hash TEXT NOT NULL,
    notes_hash TEXT NOT NULL,
    review_digest TEXT NOT NULL,
    signoff_hash TEXT NOT NULL,
    pack_hash TEXT NOT NULL,
    pack_json TEXT NOT NULL,
    preparer TEXT NOT NULL CHECK(trim(preparer) <> ''),
    signatories TEXT NOT NULL CHECK(trim(signatories) <> ''),
    board_approved_on TEXT NOT NULL,
    audited INTEGER NOT NULL DEFAULT 0 CHECK(audited IN (0, 1)),
    auditor_name TEXT NOT NULL DEFAULT '',
    auditor_report_on TEXT NOT NULL DEFAULT '',
    created_by INTEGER REFERENCES users(id),
    created_at TEXT NOT NULL,
    superseded_at TEXT,
    superseded_by INTEGER REFERENCES users(id),
    supersede_reason TEXT NOT NULL DEFAULT '',
    UNIQUE(year, version),
    CHECK(board_approved_on >= end_date),
    CHECK(audited = 0 OR (trim(auditor_name) <> '' AND auditor_report_on >= end_date))
);
CREATE UNIQUE INDEX idx_statement_versions_active ON statement_versions(year) WHERE superseded_at IS NULL;

CREATE TRIGGER statement_versions_no_delete BEFORE DELETE ON statement_versions
BEGIN
    SELECT RAISE(ABORT, 'statement versions are immutable');
END;

CREATE TRIGGER statement_versions_supersede_only BEFORE UPDATE ON statement_versions
WHEN OLD.superseded_at IS NOT NULL
  OR NEW.superseded_at IS NULL
  OR trim(NEW.supersede_reason) = ''
  OR NEW.id != OLD.id OR NEW.year != OLD.year OR NEW.version != OLD.version
  OR NEW.seal_id != OLD.seal_id OR NEW.start_date != OLD.start_date OR NEW.end_date != OLD.end_date
  OR NEW.ledger_digest != OLD.ledger_digest OR NEW.statements_hash != OLD.statements_hash
  OR NEW.comparatives_hash != OLD.comparatives_hash OR NEW.notes_hash != OLD.notes_hash
  OR NEW.review_digest != OLD.review_digest OR NEW.signoff_hash != OLD.signoff_hash
  OR NEW.pack_hash != OLD.pack_hash OR NEW.pack_json != OLD.pack_json
  OR NEW.preparer != OLD.preparer OR NEW.signatories != OLD.signatories
  OR NEW.board_approved_on != OLD.board_approved_on OR NEW.audited != OLD.audited
  OR NEW.auditor_name != OLD.auditor_name OR NEW.auditor_report_on != OLD.auditor_report_on
  OR NEW.created_by IS NOT OLD.created_by OR NEW.created_at != OLD.created_at
BEGIN
    SELECT RAISE(ABORT, 'a sealed statement version is immutable; reopen the year to supersede it');
END;

-- The general meeting adopts the signed statements later; adoption is a
-- separate immutable record of the version it adopted.
CREATE TABLE statement_adoptions (
    version_id INTEGER PRIMARY KEY REFERENCES statement_versions(id),
    adopted_on TEXT NOT NULL,
    note TEXT NOT NULL DEFAULT '',
    recorded_by INTEGER REFERENCES users(id),
    recorded_at TEXT NOT NULL
) WITHOUT ROWID;

CREATE TRIGGER statement_adoptions_no_update BEFORE UPDATE ON statement_adoptions
BEGIN
    SELECT RAISE(ABORT, 'adoption evidence is immutable');
END;

CREATE TRIGGER statement_adoptions_no_delete BEFORE DELETE ON statement_adoptions
BEGIN
    SELECT RAISE(ABORT, 'adoption evidence is immutable');
END;

CREATE TABLE statutory_filing_events (
    id INTEGER PRIMARY KEY,
    year INTEGER NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('6b', 'prh')),
    stage TEXT NOT NULL CHECK(stage IN ('prepared', 'submitted', 'accepted')),
    version_id INTEGER NOT NULL REFERENCES statement_versions(id),
    channel TEXT NOT NULL DEFAULT '',
    evidence_date TEXT NOT NULL,
    reference TEXT NOT NULL DEFAULT '',
    voucher_id INTEGER REFERENCES vouchers(id),
    note TEXT NOT NULL DEFAULT '',
    recorded_by INTEGER REFERENCES users(id),
    recorded_at TEXT NOT NULL,
    UNIQUE(version_id, kind, stage),
    CHECK(stage = 'prepared' OR trim(reference) <> '' OR voucher_id IS NOT NULL),
    CHECK((stage = 'submitted' AND channel IN ('omavero', 'ytj', 'paper')) OR (stage <> 'submitted' AND channel = '')),
    CHECK(kind = 'prh' OR channel <> 'ytj')
);

CREATE TRIGGER statutory_filing_events_no_update BEFORE UPDATE ON statutory_filing_events
BEGIN
    SELECT RAISE(ABORT, 'statutory filing evidence is immutable');
END;

CREATE TRIGGER statutory_filing_events_no_delete BEFORE DELETE ON statutory_filing_events
BEGIN
    SELECT RAISE(ABORT, 'statutory filing evidence is immutable');
END;

-- Notes belong to the sealed statement version; they cannot change while the
-- year is sealed (P0.2 controlled reopen first).
CREATE TRIGGER year_end_notes_sealed_insert BEFORE INSERT ON year_end_notes
WHEN EXISTS (SELECT 1 FROM fiscal_year_seals WHERE year = NEW.year AND reopened_at IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'notes of a sealed financial year are frozen');
END;

CREATE TRIGGER year_end_notes_sealed_update BEFORE UPDATE ON year_end_notes
WHEN EXISTS (SELECT 1 FROM fiscal_year_seals WHERE year IN (OLD.year, NEW.year) AND reopened_at IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'notes of a sealed financial year are frozen');
END;

CREATE TRIGGER year_end_notes_sealed_delete BEFORE DELETE ON year_end_notes
WHEN EXISTS (SELECT 1 FROM fiscal_year_seals WHERE year = OLD.year AND reopened_at IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'notes of a sealed financial year are frozen');
END;
