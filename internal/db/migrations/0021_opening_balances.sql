-- P1.1 guided opening balances (tilinavaus) and opening open items.
--
-- An opening is staged as a draft payload (cutover date, balance-sheet
-- balances, itemised receivables/payables, fixed assets, prior-year
-- comparatives and provenance), previewed and then posted once as one
-- balanced journal entry (source_type 'opening'). A posted opening is never
-- edited: it is replaced by reversing its entry and posting a new one while
-- the cutover month carries no lock. A company with nothing to open records a
-- skip with an attestation instead. Rows are never deleted.

CREATE TABLE opening_balances (
    id INTEGER PRIMARY KEY,
    status TEXT NOT NULL CHECK(status IN ('draft', 'posted', 'skipped', 'superseded', 'discarded')),
    cutover_date TEXT NOT NULL DEFAULT '',
    payload_json TEXT NOT NULL DEFAULT '{}',
    payload_sha256 TEXT NOT NULL DEFAULT '',
    not_itemised INTEGER NOT NULL DEFAULT 0 CHECK(not_itemised IN (0, 1)),
    -- Not-itemised or skip attestation in the preparer's words.
    attestation TEXT NOT NULL DEFAULT '',
    -- Provenance of the figures (previous system, report, date).
    source_note TEXT NOT NULL DEFAULT '',
    journal_entry_id INTEGER REFERENCES journal_entries(id),
    reversal_entry_id INTEGER REFERENCES journal_entries(id),
    replaces_id INTEGER REFERENCES opening_balances(id),
    superseded_by INTEGER REFERENCES opening_balances(id),
    superseded_reason TEXT NOT NULL DEFAULT '',
    created_by INTEGER REFERENCES users(id),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    posted_by INTEGER REFERENCES users(id),
    posted_at TEXT,
    CHECK(status != 'posted' OR journal_entry_id IS NOT NULL),
    CHECK(status != 'skipped' OR trim(attestation) != '')
);

-- One draft and one active (posted or skipped) opening at a time.
CREATE UNIQUE INDEX idx_opening_balances_draft ON opening_balances(status) WHERE status = 'draft';
CREATE UNIQUE INDEX idx_opening_balances_active ON opening_balances((status IN ('posted', 'skipped')))
    WHERE status IN ('posted', 'skipped');

CREATE TRIGGER opening_balances_no_delete
BEFORE DELETE ON opening_balances
BEGIN
    SELECT RAISE(ABORT, 'opening balance history is append-only');
END;

CREATE TRIGGER opening_balances_immutable
BEFORE UPDATE ON opening_balances
WHEN OLD.status != 'draft' AND (
       NEW.id != OLD.id
    OR NEW.cutover_date != OLD.cutover_date
    OR NEW.payload_json != OLD.payload_json
    OR NEW.payload_sha256 != OLD.payload_sha256
    OR NEW.not_itemised != OLD.not_itemised
    OR NEW.attestation != OLD.attestation
    OR NEW.source_note != OLD.source_note
    OR NEW.journal_entry_id IS NOT OLD.journal_entry_id
    OR NEW.replaces_id IS NOT OLD.replaces_id
    OR NEW.created_by IS NOT OLD.created_by
    OR NEW.created_at != OLD.created_at
    OR NEW.posted_by IS NOT OLD.posted_by
    OR NEW.posted_at IS NOT OLD.posted_at
    OR OLD.status IN ('superseded', 'discarded')
    OR NOT (NEW.status = 'superseded' AND OLD.status IN ('posted', 'skipped') AND trim(NEW.superseded_reason) != ''))
BEGIN
    SELECT RAISE(ABORT, 'posted opening balances are immutable; replace them through the opening balances workflow');
END;

-- Opening open items are ordinary invoice rows marked with their opening.
-- They carry no lines and no tax events: settling them moves only the
-- receivable or payable and never creates revenue, purchases or VAT.
-- The original invoice number of an opening receivable is kept in
-- opening_ref; the app's own gap-free number sequence stays untouched, and a
-- replaced opening may reuse the same original numbers.
ALTER TABLE sales_invoices ADD COLUMN opening_id INTEGER REFERENCES opening_balances(id);
ALTER TABLE sales_invoices ADD COLUMN opening_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE purchase_invoices ADD COLUMN opening_id INTEGER REFERENCES opening_balances(id);
CREATE UNIQUE INDEX idx_sales_invoices_opening ON sales_invoices(opening_id, opening_ref) WHERE opening_id IS NOT NULL;
CREATE INDEX idx_purchase_invoices_opening ON purchase_invoices(opening_id) WHERE opening_id IS NOT NULL;

CREATE TRIGGER sales_invoices_opening_fixed
BEFORE UPDATE OF opening_id, opening_ref ON sales_invoices
WHEN NEW.opening_id IS NOT OLD.opening_id OR NEW.opening_ref != OLD.opening_ref
BEGIN
    SELECT RAISE(ABORT, 'the opening mark of an invoice is immutable');
END;

CREATE TRIGGER purchase_invoices_opening_fixed
BEFORE UPDATE OF opening_id ON purchase_invoices
WHEN NEW.opening_id IS NOT OLD.opening_id
BEGIN
    SELECT RAISE(ABORT, 'the opening mark of an invoice is immutable');
END;

CREATE TRIGGER purchase_invoices_opening_lines
BEFORE INSERT ON purchase_invoice_lines
WHEN (SELECT opening_id FROM purchase_invoices WHERE id = NEW.invoice_id) IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'opening items have no invoice lines');
END;

CREATE TRIGGER sales_invoices_opening_lines
BEFORE INSERT ON sales_invoice_lines
WHEN (SELECT opening_id FROM sales_invoices WHERE id = NEW.invoice_id) IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'opening items have no invoice lines');
END;

-- Fixed assets brought in by an opening keep the depreciation accumulated
-- before the cutover, so the register continues from the net book value.
ALTER TABLE assets ADD COLUMN opening_id INTEGER REFERENCES opening_balances(id);
ALTER TABLE assets ADD COLUMN opening_accumulated_cents INTEGER NOT NULL DEFAULT 0 CHECK(opening_accumulated_cents >= 0);
