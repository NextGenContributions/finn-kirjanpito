-- One company per database. Do not infer verification for existing vouchers.
CREATE TABLE purchase_drafts (
    id INTEGER PRIMARY KEY,
    owner_id INTEGER NOT NULL REFERENCES users(id),
    status TEXT NOT NULL DEFAULT 'draft' CHECK(status IN ('draft','staged','posted','archived')),
    revision INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    invoice_id INTEGER UNIQUE REFERENCES purchase_invoices(id),
    journal_entry_id INTEGER UNIQUE REFERENCES journal_entries(id),
    posted_at TEXT,
    input_digest TEXT,
    override_type TEXT NOT NULL DEFAULT '' CHECK(override_type IN ('','bank_statement','internal_voucher')),
    override_reference TEXT NOT NULL DEFAULT '',
    override_reason TEXT NOT NULL DEFAULT '',
    CHECK ((invoice_id IS NULL) = (journal_entry_id IS NULL)),
    CHECK ((invoice_id IS NULL AND status <> 'posted') OR
           (invoice_id IS NOT NULL AND status IN ('posted','archived') AND input_digest IS NOT NULL))
);
CREATE INDEX purchase_draft_owner ON purchase_drafts(owner_id,status);

-- Original name, MIME, size, SHA-256, uploader and upload time live in vouchers.
-- Keep the link even after removal: a discarded original must not be recycled.
CREATE TABLE purchase_documents (
    voucher_id INTEGER PRIMARY KEY REFERENCES vouchers(id),
    draft_id INTEGER NOT NULL REFERENCES purchase_drafts(id),
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    verified_by INTEGER REFERENCES users(id),
    verified_at TEXT,
    removed_by INTEGER REFERENCES users(id),
    removed_at TEXT,
    CHECK ((verified_by IS NULL) = (verified_at IS NULL)),
    CHECK ((removed_by IS NULL) = (removed_at IS NULL))
);
CREATE INDEX purchase_document_draft ON purchase_documents(draft_id);

-- A pending confirmation must not survive a change of company or tax calendar.
CREATE TRIGGER purchase_review_calendar AFTER UPDATE ON company
WHEN OLD.business_id <> NEW.business_id OR OLD.vat_registered <> NEW.vat_registered
  OR OLD.vat_period <> NEW.vat_period OR OLD.fy_start_month <> NEW.fy_start_month
  OR OLD.book_start_date <> NEW.book_start_date OR OLD.vat_start_date <> NEW.vat_start_date
  OR OLD.vat_end_date <> NEW.vat_end_date
BEGIN
    UPDATE purchase_drafts SET revision=revision+1 WHERE status IN ('draft','staged');
END;

CREATE TRIGGER purchase_document_retained BEFORE DELETE ON purchase_documents
BEGIN
    SELECT RAISE(ABORT, 'purchase documents are retained');
END;
CREATE TRIGGER purchase_document_locked BEFORE UPDATE ON purchase_documents
WHEN OLD.voucher_id <> NEW.voucher_id OR OLD.draft_id <> NEW.draft_id OR OLD.removed_at IS NOT NULL
  OR (OLD.verified_at IS NOT NULL AND (OLD.verified_at IS NOT NEW.verified_at OR OLD.verified_by IS NOT NEW.verified_by))
  OR (SELECT status FROM purchase_drafts WHERE id=OLD.draft_id) <> 'staged'
BEGIN
    SELECT RAISE(ABORT, 'purchase evidence is immutable');
END;
CREATE TRIGGER purchase_voucher_locked BEFORE UPDATE ON vouchers
WHEN EXISTS (SELECT 1 FROM purchase_documents WHERE voucher_id=OLD.id)
 AND (OLD.journal_entry_id IS NOT NULL OR OLD.sha256 <> NEW.sha256 OR OLD.path <> NEW.path
      OR OLD.filename <> NEW.filename OR OLD.mime <> NEW.mime OR OLD.size <> NEW.size
      OR OLD.uploaded_by IS NOT NEW.uploaded_by OR OLD.uploaded_at <> NEW.uploaded_at)
BEGIN
    SELECT RAISE(ABORT, 'purchase original is immutable');
END;
-- Historical hashes may already repeat. Enforce uniqueness prospectively.
CREATE INDEX voucher_hash ON vouchers(sha256);
CREATE TRIGGER voucher_duplicate BEFORE INSERT ON vouchers
WHEN EXISTS (SELECT 1 FROM vouchers WHERE sha256 = NEW.sha256)
BEGIN
    SELECT RAISE(ABORT, 'duplicate voucher');
END;

ALTER TABLE journal_entries ADD COLUMN support_reference TEXT NOT NULL DEFAULT '';
CREATE TRIGGER journal_support_immutable BEFORE UPDATE OF support_reference ON journal_entries
BEGIN
    SELECT RAISE(ABORT, 'journal support is immutable');
END;
