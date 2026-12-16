-- Existing EU deadline marks remain local reminders, not filing evidence.
CREATE TABLE eu_sales_list_revisions (
    id INTEGER PRIMARY KEY,
    period TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK(revision >= 1),
    mode TEXT NOT NULL CHECK(mode IN ('original', 'replacement')),
    replaces_id INTEGER REFERENCES eu_sales_list_revisions(id),
    reason TEXT NOT NULL,
    input_digest TEXT NOT NULL CHECK(length(input_digest) = 64),
    snapshot_json TEXT NOT NULL,
    delta_json TEXT NOT NULL,
    confirmed_by INTEGER REFERENCES users(id),
    confirmed_at TEXT NOT NULL,
    UNIQUE(period, revision),
    CHECK((mode = 'original' AND replaces_id IS NULL AND reason = '') OR
          (mode = 'replacement' AND replaces_id IS NOT NULL AND trim(reason) <> ''))
);

CREATE TRIGGER eu_sales_list_revisions_no_replace
BEFORE INSERT ON eu_sales_list_revisions
WHEN EXISTS (SELECT 1 FROM eu_sales_list_revisions
             WHERE id = NEW.id OR (period = NEW.period AND revision = NEW.revision))
BEGIN
    SELECT RAISE(ABORT, 'EU sales list revisions are immutable');
END;

CREATE TRIGGER eu_sales_list_revisions_no_update BEFORE UPDATE ON eu_sales_list_revisions
BEGIN
    SELECT RAISE(ABORT, 'EU sales list revisions are immutable');
END;

CREATE TRIGGER eu_sales_list_revisions_no_delete BEFORE DELETE ON eu_sales_list_revisions
BEGIN
    SELECT RAISE(ABORT, 'EU sales list revisions are immutable');
END;

CREATE TABLE eu_sales_list_evidence (
    revision_id INTEGER NOT NULL REFERENCES eu_sales_list_revisions(id),
    stage TEXT NOT NULL CHECK(stage IN ('submitted', 'accepted')),
    channel TEXT NOT NULL,
    evidence_date TEXT NOT NULL,
    reference TEXT NOT NULL,
    voucher_id INTEGER REFERENCES vouchers(id),
    note TEXT NOT NULL,
    recorded_by INTEGER REFERENCES users(id),
    recorded_at TEXT NOT NULL,
    PRIMARY KEY(revision_id, stage),
    CHECK(trim(reference) <> '' OR voucher_id IS NOT NULL),
    CHECK((stage = 'submitted' AND channel IN ('omavero', 'file_upload', 'paper')) OR
          (stage = 'accepted' AND channel = ''))
) WITHOUT ROWID;

CREATE TRIGGER eu_sales_list_evidence_no_replace
BEFORE INSERT ON eu_sales_list_evidence
WHEN EXISTS (SELECT 1 FROM eu_sales_list_evidence
             WHERE revision_id = NEW.revision_id AND stage = NEW.stage)
BEGIN
    SELECT RAISE(ABORT, 'EU sales list evidence is immutable');
END;

CREATE TRIGGER eu_sales_list_evidence_no_update BEFORE UPDATE ON eu_sales_list_evidence
BEGIN
    SELECT RAISE(ABORT, 'EU sales list evidence is immutable');
END;

CREATE TRIGGER eu_sales_list_evidence_no_delete BEFORE DELETE ON eu_sales_list_evidence
BEGIN
    SELECT RAISE(ABORT, 'EU sales list evidence is immutable');
END;
