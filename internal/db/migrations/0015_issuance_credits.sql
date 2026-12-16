-- P0.4 issuance and credits.
--
-- An issued sales document keeps a frozen snapshot of the facts printed on it
-- (parties, dates, terms, lines, VAT breakdown, legal wording) and the rendered
-- copy with its hash, independent of later company or contact edits. A credit
-- is a separately numbered document linked to the original; the original is
-- never rewritten. Delivery is recorded separately from issue.

ALTER TABLE sales_invoices ADD COLUMN supply_date TEXT NOT NULL DEFAULT '';
ALTER TABLE sales_invoices ADD COLUMN issued_at TEXT;
ALTER TABLE sales_invoices ADD COLUMN credit_status TEXT NOT NULL DEFAULT 'none'
    CHECK(credit_status IN ('none', 'partial', 'full'));

-- Legacy issue time comes from the finalise audit entry; nothing is invented
-- when the audit row is missing.
UPDATE sales_invoices SET issued_at = (
    SELECT MIN(a.at) FROM audit_log a
    WHERE a.action = 'sales_invoice_finalised' AND a.entity = 'sales_invoices' AND a.entity_id = sales_invoices.id)
WHERE status != 'draft';
UPDATE sales_invoices SET credit_status = 'full' WHERE status = 'credited';

-- Rendered copies of issued documents. snapshot_json is the frozen fact set;
-- content is the archived rendering of exactly that snapshot.
CREATE TABLE issued_documents (
    id INTEGER PRIMARY KEY,
    doc_type TEXT NOT NULL CHECK(doc_type IN ('sales_invoice', 'sales_credit_note')),
    doc_id INTEGER NOT NULL,
    number TEXT NOT NULL CHECK(trim(number) != ''),
    snapshot_json TEXT NOT NULL,
    snapshot_sha256 TEXT NOT NULL CHECK(length(snapshot_sha256) = 64),
    render_version TEXT NOT NULL,
    wording_version TEXT NOT NULL,
    content_type TEXT NOT NULL,
    content BLOB NOT NULL,
    content_sha256 TEXT NOT NULL CHECK(length(content_sha256) = 64),
    frozen_at TEXT NOT NULL,
    frozen_by INTEGER REFERENCES users(id),
    UNIQUE(doc_type, doc_id),
    UNIQUE(doc_type, number)
);

CREATE TRIGGER issued_documents_no_update
BEFORE UPDATE ON issued_documents
BEGIN
    SELECT RAISE(ABORT, 'issued documents are immutable');
END;

CREATE TRIGGER issued_documents_no_delete
BEFORE DELETE ON issued_documents
BEGIN
    SELECT RAISE(ABORT, 'issued documents are immutable');
END;

-- Credit notes: own number sequence, link to the original, signed (negative)
-- amounts at the original line rates and treatments, own date and tax point.
-- purpose distinguishes a commercial credit (reported in its own period) from
-- the correction of an erroneous original (reported in the original period).
CREATE TABLE sales_credit_notes (
    id INTEGER PRIMARY KEY,
    number TEXT NOT NULL UNIQUE CHECK(trim(number) != ''),
    invoice_id INTEGER NOT NULL REFERENCES sales_invoices(id),
    date TEXT NOT NULL,
    vat_date TEXT NOT NULL,
    purpose TEXT NOT NULL CHECK(purpose IN ('commercial', 'error_correction')),
    scope TEXT NOT NULL CHECK(scope IN ('full', 'partial')),
    reason TEXT NOT NULL CHECK(trim(reason) != ''),
    total_net_cents INTEGER NOT NULL CHECK(total_net_cents <= 0),
    total_vat_cents INTEGER NOT NULL CHECK(total_vat_cents <= 0),
    total_gross_cents INTEGER NOT NULL CHECK(total_gross_cents < 0),
    journal_entry_id INTEGER NOT NULL UNIQUE REFERENCES journal_entries(id),
    -- 1 for invoices issued before line tax facts: the credit mirrors the original entry.
    legacy_reversal INTEGER NOT NULL DEFAULT 0 CHECK(legacy_reversal IN (0, 1)),
    created_by INTEGER REFERENCES users(id),
    created_at TEXT NOT NULL
);

CREATE INDEX idx_sales_credit_notes_invoice ON sales_credit_notes(invoice_id);

CREATE TABLE sales_credit_note_lines (
    id INTEGER PRIMARY KEY,
    credit_note_id INTEGER NOT NULL REFERENCES sales_credit_notes(id),
    invoice_line_id INTEGER NOT NULL REFERENCES sales_invoice_lines(id),
    description TEXT NOT NULL,
    -- Credited quantity (negative); 0 for a price reduction without returned quantity.
    qty_milli INTEGER NOT NULL CHECK(qty_milli <= 0),
    unit_price_cents INTEGER NOT NULL,
    vat_rate_bp INTEGER NOT NULL CHECK(vat_rate_bp >= 0),
    vat_code TEXT NOT NULL DEFAULT '',
    exempt_grounds TEXT NOT NULL DEFAULT '',
    net_cents INTEGER NOT NULL CHECK(net_cents <= 0),
    vat_cents INTEGER NOT NULL CHECK(vat_cents <= 0),
    gross_cents INTEGER NOT NULL CHECK(gross_cents <= 0)
);

CREATE INDEX idx_sales_credit_note_lines_note ON sales_credit_note_lines(credit_note_id);
CREATE INDEX idx_sales_credit_note_lines_line ON sales_credit_note_lines(invoice_line_id);

-- A line may never be credited beyond what remains of it.
CREATE TRIGGER sales_credit_note_lines_bounded
BEFORE INSERT ON sales_credit_note_lines
BEGIN
    SELECT RAISE(ABORT, 'credit exceeds the remaining amount of the invoice line')
    WHERE EXISTS (
        SELECT 1 FROM sales_invoice_lines l
        WHERE l.id = NEW.invoice_line_id AND (
            l.gross_cents + NEW.gross_cents + COALESCE((SELECT SUM(c.gross_cents) FROM sales_credit_note_lines c WHERE c.invoice_line_id = l.id), 0) < 0
         OR l.net_cents + NEW.net_cents + COALESCE((SELECT SUM(c.net_cents) FROM sales_credit_note_lines c WHERE c.invoice_line_id = l.id), 0) < 0
         OR l.vat_cents + NEW.vat_cents + COALESCE((SELECT SUM(c.vat_cents) FROM sales_credit_note_lines c WHERE c.invoice_line_id = l.id), 0) < 0
         OR l.qty_milli + NEW.qty_milli + COALESCE((SELECT SUM(c.qty_milli) FROM sales_credit_note_lines c WHERE c.invoice_line_id = l.id), 0) < 0));
END;

CREATE TRIGGER sales_credit_notes_no_update
BEFORE UPDATE ON sales_credit_notes
BEGIN
    SELECT RAISE(ABORT, 'credit notes are immutable');
END;

CREATE TRIGGER sales_credit_notes_no_delete
BEFORE DELETE ON sales_credit_notes
BEGIN
    SELECT RAISE(ABORT, 'credit notes are immutable');
END;

CREATE TRIGGER sales_credit_note_lines_no_update
BEFORE UPDATE ON sales_credit_note_lines
BEGIN
    SELECT RAISE(ABORT, 'credit notes are immutable');
END;

CREATE TRIGGER sales_credit_note_lines_no_delete
BEFORE DELETE ON sales_credit_note_lines
BEGIN
    SELECT RAISE(ABORT, 'credit notes are immutable');
END;

-- Delivery is a separate, append-only fact; issuing never implies delivery.
CREATE TABLE document_deliveries (
    id INTEGER PRIMARY KEY,
    doc_type TEXT NOT NULL CHECK(doc_type IN ('sales_invoice', 'sales_credit_note')),
    doc_id INTEGER NOT NULL,
    delivered_on TEXT NOT NULL,
    method TEXT NOT NULL CHECK(method IN ('email', 'post', 'e_invoice', 'hand', 'portal', 'other')),
    recipient TEXT NOT NULL DEFAULT '',
    note TEXT NOT NULL DEFAULT '',
    recorded_at TEXT NOT NULL,
    recorded_by INTEGER REFERENCES users(id)
);

CREATE INDEX idx_document_deliveries_doc ON document_deliveries(doc_type, doc_id);

CREATE TRIGGER document_deliveries_no_update
BEFORE UPDATE ON document_deliveries
BEGIN
    SELECT RAISE(ABORT, 'delivery records are append-only');
END;

CREATE TRIGGER document_deliveries_no_delete
BEFORE DELETE ON document_deliveries
BEGIN
    SELECT RAISE(ABORT, 'delivery records are append-only');
END;

-- Issued invoices are never rewritten: only the lifecycle status and the
-- credit status change after issue, and an issued invoice cannot return to draft.
CREATE TRIGGER sales_invoices_issued_immutable
BEFORE UPDATE ON sales_invoices
WHEN OLD.status != 'draft' AND (
       NEW.status = 'draft'
    OR NEW.id != OLD.id
    OR NEW.number IS NOT OLD.number
    OR NEW.contact_id IS NOT OLD.contact_id
    OR NEW.customer_name != OLD.customer_name
    OR NEW.date != OLD.date
    OR NEW.due_date != OLD.due_date
    OR NEW.notes != OLD.notes
    OR NEW.vat_treatment != OLD.vat_treatment
    OR NEW.vat_scope_reason != OLD.vat_scope_reason
    OR NEW.vat_date != OLD.vat_date
    OR NEW.vat_scenario != OLD.vat_scenario
    OR NEW.price_basis != OLD.price_basis
    OR NEW.supply_date != OLD.supply_date
    OR NEW.total_net_cents != OLD.total_net_cents
    OR NEW.total_vat_cents != OLD.total_vat_cents
    OR NEW.total_gross_cents != OLD.total_gross_cents
    OR NEW.journal_entry_id IS NOT OLD.journal_entry_id
    OR NEW.created_at != OLD.created_at
    OR NEW.issued_at IS NOT OLD.issued_at)
BEGIN
    SELECT RAISE(ABORT, 'issued sales invoices are immutable; issue a credit note instead');
END;

CREATE TRIGGER sales_invoices_issued_no_delete
BEFORE DELETE ON sales_invoices
WHEN OLD.status != 'draft'
BEGIN
    SELECT RAISE(ABORT, 'issued sales invoices are immutable; issue a credit note instead');
END;

CREATE TRIGGER sales_invoice_lines_issued_no_update
BEFORE UPDATE ON sales_invoice_lines
WHEN (SELECT status FROM sales_invoices WHERE id = OLD.invoice_id) != 'draft'
BEGIN
    SELECT RAISE(ABORT, 'issued sales invoices are immutable; issue a credit note instead');
END;

CREATE TRIGGER sales_invoice_lines_issued_no_delete
BEFORE DELETE ON sales_invoice_lines
WHEN (SELECT status FROM sales_invoices WHERE id = OLD.invoice_id) != 'draft'
BEGIN
    SELECT RAISE(ABORT, 'issued sales invoices are immutable; issue a credit note instead');
END;

CREATE TRIGGER sales_invoice_lines_issued_no_insert
BEFORE INSERT ON sales_invoice_lines
WHEN (SELECT status FROM sales_invoices WHERE id = NEW.invoice_id) != 'draft'
BEGIN
    SELECT RAISE(ABORT, 'issued sales invoices are immutable; issue a credit note instead');
END;

-- Signed adjustments never exceed the tax event they adjust, so the same
-- amount cannot be credited twice even outside the credit-note workflow.
CREATE TRIGGER tax_events_adjustment_bounded
BEFORE INSERT ON tax_events
WHEN NEW.adjustment_of IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'adjustment exceeds the remaining amount of the original tax event')
    WHERE EXISTS (
        SELECT 1 FROM tax_events o
        WHERE o.id = NEW.adjustment_of AND (
            (o.base_cents >= 0 AND o.base_cents + NEW.base_cents + COALESCE((SELECT SUM(a.base_cents) FROM tax_events a WHERE a.adjustment_of = o.id), 0) < 0)
         OR (o.base_cents <= 0 AND o.base_cents + NEW.base_cents + COALESCE((SELECT SUM(a.base_cents) FROM tax_events a WHERE a.adjustment_of = o.id), 0) > 0)
         OR (o.vat_cents >= 0 AND o.vat_cents + NEW.vat_cents + COALESCE((SELECT SUM(a.vat_cents) FROM tax_events a WHERE a.adjustment_of = o.id), 0) < 0)
         OR (o.vat_cents <= 0 AND o.vat_cents + NEW.vat_cents + COALESCE((SELECT SUM(a.vat_cents) FROM tax_events a WHERE a.adjustment_of = o.id), 0) > 0)));
END;
