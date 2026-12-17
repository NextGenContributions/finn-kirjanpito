-- P1.10 purchase review assistant. A local, deterministic text-layer reading
-- of one uploaded original proposes purchase fields on an unposted draft. The
-- proposal never posts anything: a person reviews every field, and posting
-- through the P0.5 evidence workflow must match the reviewed values.
CREATE TABLE purchase_imports (
    draft_id INTEGER PRIMARY KEY REFERENCES purchase_drafts(id),
    voucher_id INTEGER NOT NULL UNIQUE REFERENCES vouchers(id),
    -- text: fields were read from the text layer; no_text: scanned/image-only;
    -- encrypted/unreadable: nothing could be read. Only 'text' proposes values.
    text_status TEXT NOT NULL CHECK(text_status IN ('text','no_text','encrypted','unreadable')),
    extractor_version INTEGER NOT NULL CHECK(extractor_version >= 1),
    text_sha256 TEXT NOT NULL DEFAULT '',
    warnings_json TEXT NOT NULL DEFAULT '[]',
    review_status TEXT NOT NULL DEFAULT 'pending' CHECK(review_status IN ('pending','reviewed')),
    reviewed_by INTEGER REFERENCES users(id),
    reviewed_at TEXT,
    -- Set when a field value was supplied through the in-app assistant.
    ai_assisted INTEGER NOT NULL DEFAULT 0 CHECK(ai_assisted IN (0,1)),
    duplicate_reason TEXT NOT NULL DEFAULT '',
    created_by INTEGER NOT NULL REFERENCES users(id),
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK ((reviewed_by IS NULL) = (reviewed_at IS NULL)),
    CHECK (review_status = 'pending' OR reviewed_at IS NOT NULL)
);

-- One row per proposed field. extracted_* never change; value/source record the
-- reviewer's decision (source extracted = accepted unchanged).
CREATE TABLE purchase_import_fields (
    draft_id INTEGER NOT NULL REFERENCES purchase_imports(draft_id),
    field TEXT NOT NULL CHECK(field IN ('supplier_name','business_id','invoice_number','invoice_date','due_date',
        'currency','net_total','vat_total','gross_total','vat_rate','iban','reference')),
    extracted_value TEXT NOT NULL DEFAULT '',
    confidence INTEGER NOT NULL DEFAULT 0 CHECK(confidence BETWEEN 0 AND 100),
    snippet TEXT NOT NULL DEFAULT '',
    location TEXT NOT NULL DEFAULT '',
    value TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT '' CHECK(source IN ('','extracted','manual','ai_assisted')),
    confirmed INTEGER NOT NULL DEFAULT 0 CHECK(confirmed IN (0,1)),
    PRIMARY KEY (draft_id, field)
);

-- Every reviewer change, oldest first.
CREATE TABLE purchase_import_edits (
    id INTEGER PRIMARY KEY,
    draft_id INTEGER NOT NULL REFERENCES purchase_imports(draft_id),
    field TEXT NOT NULL,
    old_value TEXT NOT NULL,
    new_value TEXT NOT NULL,
    source TEXT NOT NULL CHECK(source IN ('manual','ai_assisted')),
    edited_by INTEGER NOT NULL REFERENCES users(id),
    edited_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX purchase_import_edits_draft ON purchase_import_edits(draft_id, id);

CREATE TRIGGER purchase_import_retained BEFORE DELETE ON purchase_imports
BEGIN
    SELECT RAISE(ABORT, 'purchase import provenance is retained');
END;
CREATE TRIGGER purchase_import_fields_retained BEFORE DELETE ON purchase_import_fields
BEGIN
    SELECT RAISE(ABORT, 'purchase import provenance is retained');
END;
CREATE TRIGGER purchase_import_edits_immutable BEFORE UPDATE ON purchase_import_edits
BEGIN
    SELECT RAISE(ABORT, 'purchase import edits are append-only');
END;
CREATE TRIGGER purchase_import_edits_retained BEFORE DELETE ON purchase_import_edits
BEGIN
    SELECT RAISE(ABORT, 'purchase import edits are append-only');
END;
CREATE TRIGGER purchase_import_locked BEFORE UPDATE ON purchase_imports
WHEN NEW.draft_id IS NOT OLD.draft_id OR NEW.voucher_id IS NOT OLD.voucher_id OR NEW.text_status IS NOT OLD.text_status
  OR NEW.extractor_version IS NOT OLD.extractor_version OR NEW.text_sha256 IS NOT OLD.text_sha256
  OR NEW.warnings_json IS NOT OLD.warnings_json OR NEW.created_by IS NOT OLD.created_by OR NEW.created_at IS NOT OLD.created_at
  OR (SELECT status FROM purchase_drafts WHERE id = OLD.draft_id) NOT IN ('draft','staged')
BEGIN
    SELECT RAISE(ABORT, 'purchase import is immutable');
END;
CREATE TRIGGER purchase_import_fields_locked BEFORE UPDATE ON purchase_import_fields
WHEN NEW.draft_id IS NOT OLD.draft_id OR NEW.field IS NOT OLD.field OR NEW.extracted_value IS NOT OLD.extracted_value
  OR NEW.confidence IS NOT OLD.confidence OR NEW.snippet IS NOT OLD.snippet OR NEW.location IS NOT OLD.location
  OR (SELECT status FROM purchase_drafts WHERE id = OLD.draft_id) NOT IN ('draft','staged')
BEGIN
    SELECT RAISE(ABORT, 'purchase import provenance is immutable');
END;
